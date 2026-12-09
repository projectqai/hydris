import { clone, create } from "@bufbuild/protobuf";
import { type Timestamp, timestampFromMs, timestampMs } from "@bufbuild/protobuf/wkt";
import { createMapEngine, type DrawnState } from "@hydris/map-engine/engine";
import { encodeJson, type Json } from "@hydris/map-engine/engine/json";
import type { MapViewState, WireDelta, WireEntity } from "@hydris/map-engine/engine/map-delta";
import type { EntityData } from "@hydris/map-engine/types";
import type { Entity } from "@projectqai/proto/world";
import { EntityChange, EntitySchema, GeoSpatialComponentSchema } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

type StreamEvent = { entity?: Entity; t: EntityChange };

function createStream() {
  const queue: StreamEvent[] = [];

  let waiting: {
    resolve: (r: IteratorResult<StreamEvent>) => void;
    reject: (e: Error) => void;
  } | null = null;

  let failure: Error | null = null;

  const iterator: AsyncIterableIterator<StreamEvent> = {
    [Symbol.asyncIterator]() {
      return this;
    },
    next() {
      const event = queue.shift();

      if (event) return Promise.resolve({ value: event, done: false });

      if (failure) return Promise.reject(failure);

      return new Promise((resolve, reject) => {
        waiting = { resolve, reject };
      });
    },
  };

  const push = (event: StreamEvent) => {
    if (!waiting) {
      queue.push(event);

      return;
    }

    waiting.resolve({ value: event, done: false });
    waiting = null;
  };

  const fail = () => {
    failure = new Error("stream lost");

    if (!waiting) return;

    waiting.reject(failure);
    waiting = null;
  };

  return { iterator, push, fail };
}

type Server = {
  world: Map<string, Entity>;
  stream: ReturnType<typeof createStream> | null;
  // every version the recorder kept, in the order it kept them
  recorded: { at: number; id: string; entity: Entity | null }[];
  // how the next snapshot answers
  reply: () => { delay: number; fails: boolean; abortable: boolean };
};

const server: Server = {
  world: new Map(),
  stream: null,
  recorded: [],
  reply: () => ({ delay: 30, fails: false, abortable: true }),
};

function setWorld(entity: Entity) {
  server.world.set(entity.id, entity);
  server.recorded.push({ at: Date.now(), id: entity.id, entity });
}

function dropFromWorld(id: string) {
  server.world.delete(id);
  server.recorded.push({ at: Date.now(), id, entity: null });
}

// a snapshot clamps to the recorded range
function servedAt(at: number) {
  const first = server.recorded[0]?.at ?? at;
  const last = server.recorded.at(-1)?.at ?? at;

  return Math.min(Math.max(at, first), last);
}

// newly decoded objects, as every reply brings
function recordedAt(at: number): Map<string, Entity> {
  const latest = new Map<string, Entity | null>();

  for (const version of server.recorded) {
    if (version.at <= at) latest.set(version.id, version.entity);
  }

  return new Map(
    [...latest].flatMap(([id, entity]) => (entity ? [[id, clone(EntitySchema, entity)]] : [])),
  );
}

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: {
    watchEntities: () => {
      const stream = createStream();
      server.stream = stream;
      stream.push({ t: EntityChange.EntityChangeInvalid });

      for (const entity of server.world.values()) {
        stream.push({ entity, t: EntityChange.EntityChangeReplaced });
      }

      return stream.iterator;
    },
    getLocalNode: () => new Promise(() => {}),
  },
  historyClient: {
    // A replay sends the world at its instant. Playing, it then stays open until closed.
    replay: (req: { at: Timestamp; speed?: number }, options?: { signal?: AbortSignal }) => ({
      async *[Symbol.asyncIterator]() {
        yield await snapshotAt(req, options);

        if (req.speed !== 0) {
          await new Promise((resolve) => options?.signal?.addEventListener("abort", resolve));
        }
      },
    }),
    range: () =>
      Promise.resolve({
        min: server.recorded[0] && timestampFromMs(server.recorded[0].at),
        bytes: 0n,
        budgetBytes: 0n,
        streamBytes: 0n,
        streamBudgetBytes: 0n,
        paused: false,
      }),
    histogram: () => Promise.resolve({ bucketMs: 10_000, buckets: [], events: [] }),
  },
}));

function snapshotAt({ at }: { at: Timestamp }, options?: { signal?: AbortSignal }) {
  const { delay, fails, abortable } = server.reply();
  const served = servedAt(timestampMs(at));
  const entities = [...recordedAt(served).values()];

  return new Promise((resolve, reject) => {
    const answer = setTimeout(() => {
      if (fails) reject(new Error("deadline exceeded"));
      else resolve({ at: timestampFromMs(served), entities });
    }, delay);

    if (!abortable) return;

    options?.signal?.addEventListener("abort", () => {
      clearTimeout(answer);
      reject(new Error("aborted"));
    });
  });
}

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn(), info: vi.fn() } }));

vi.mock("@react-native-async-storage/async-storage", () => ({
  default: {
    getItem: () => Promise.resolve(null),
    setItem: () => Promise.resolve(),
    removeItem: () => Promise.resolve(),
  },
}));

import { getLiveEntities, useEntityStore } from "../store/entity-store";
import { useHistoryStore } from "../store/history-store";
import { registerMapRef, unregisterMapRef } from "../store/map-engine-store";
import { useOverlayStore } from "../store/overlay-store";
import { useSelectionStore } from "../store/selection-store";
import { SPEEDS } from "./history-playback";
import type { MapPusher } from "./map-pusher";
import { BRIDGE_CHUNK_SIZE, createStoreMapPusher, type StoreMapPusher } from "./store-map-pusher";
import { createDeltaBuilder, transformEntity } from "./transform-entities";

const NO_VIEW: MapViewState = { detectionsVisible: false, selectedId: null, trackedId: null };

function createRandom(seed: number) {
  let state = seed >>> 0;

  return () => {
    state = (state + 0x6d2b79f5) >>> 0;
    let t = state;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);

    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

type Random = ReturnType<typeof createRandom>;

const pick = <T>(random: Random, items: readonly T[]): T =>
  items[Math.floor(random() * items.length)]!;

const point = (random: Random) => ({
  latitude: 51 + random(),
  longitude: 4 + random(),
});

const geo = (random: Random) => ({ ...point(random), altitude: 0 });

const line = (random: Random) => ({
  geometry: {
    planar: { plane: { case: "line" as const, value: { points: [point(random), point(random)] } } },
  },
});

const cone = (random: Random) => ({
  geometry: {
    planar: {
      plane: {
        case: "polygon" as const,
        value: { outer: { points: [point(random), point(random), point(random)] }, holes: [] },
      },
    },
  },
});

const bearing = (random: Random) => ({ azimuth: random() * 360, elevation: 5 + random() * 40 });

const KINDS = {
  track: (id: string, random: Random) =>
    create(EntitySchema, {
      id,
      geo: geo(random),
      symbol: { milStd2525C: "SHAPMF----" },
      track: {},
    }),
  ray: (id: string, random: Random) =>
    create(EntitySchema, {
      id,
      detection: { detectorEntityId: pick(random, ["det1", "det2"]) },
      bearing: bearing(random),
      shape: line(random),
    }),
  pin: (id: string, random: Random) =>
    create(EntitySchema, {
      id,
      geo: geo(random),
      symbol: { milStd2525C: "SUGP------" },
      detection: { detectorEntityId: pick(random, ["det1", "det2"]) },
      bearing: bearing(random),
    }),
  box: (id: string, random: Random) => {
    const box = create(EntitySchema, {
      id,
      detection: {
        detectorEntityId: "cam1",
        imageBbox: { x: 1, y: 2, width: 3, height: 4, frameWidth: 640, frameHeight: 360 },
      },
    });

    if (random() < 0.5) box.geo = create(GeoSpatialComponentSchema, geo(random));

    return box;
  },
  detector: (id: string, random: Random) =>
    create(EntitySchema, {
      id,
      geo: geo(random),
      symbol: { milStd2525C: "SFGPES----" },
    }),
  camera: (id: string, random: Random) =>
    create(EntitySchema, {
      id,
      geo: geo(random),
      symbol: { milStd2525C: "SFGPES----" },
      camera: { focalPoint: "fp1" },
      sensor: { coverage: ["cov1"] },
    }),
  cone: (id: string, random: Random) => create(EntitySchema, { id, shape: cone(random) }),
  focal: (id: string, random: Random) => create(EntitySchema, { id, geo: geo(random) }),
};

type Kind = keyof typeof KINDS;

const POOL = Array.from({ length: 24 }, (_, i) => `e${i}`);

const FIXED = {
  cam1: "camera",
  cov1: "cone",
  fp1: "focal",
  det1: "detector",
  det2: "detector",
} satisfies Record<string, Kind>;

function randomEntity(random: Random): Entity {
  if (random() < 0.3) {
    const [id, fixedKind] = pick(random, Object.entries(FIXED));
    const kind = random() < 0.9 ? fixedKind : pick(random, ["track", "ray", "box"] as const);

    return KINDS[kind](id, random);
  }

  const id = pick(random, POOL);
  const kind = pick(random, ["track", "track", "ray", "ray", "pin", "box"] as const);

  return KINDS[kind](id, random);
}

const json = <T>(value: T): T => JSON.parse(JSON.stringify(value));

const neverDropped = (seq: number) => {
  throw new Error(`the map dropped delta ${seq}`);
};

// The real map engine at street zoom, where clusters need no worker. Deck draws each published frame after
// the given delay, and the caller sees the drawn state of every frame it publishes.
function createTestEngine({
  drawn,
  failed = neverDropped,
  frameDelay = () => 16,
  published = () => {},
}: {
  drawn: (seq: number) => void;
  failed?: (seq: number) => void;
  frameDelay?: () => number;
  published?: (state: DrawnState) => void;
}) {
  let frame: ReturnType<typeof setTimeout> | null = null;

  const engine = createMapEngine({
    renderer: {
      commit: () => true,
      redraw: () => true,
      publish: () => {
        published(engine.drawn());

        frame ??= setTimeout(() => {
          frame = null;
          engine.onAfterRender();
        }, frameDelay());
      },
    },
    onDrawn: drawn,
    onDeltaFailed: failed,
    createClusterWorker: () => ({ post: () => {}, dispose: () => {} }),
  });

  engine.setIntegerZoom(16);

  return engine;
}

function drawnEntities({ side }: DrawnState): Map<string, EntityData> {
  return new Map(side.entities.flatMap((entity) => (entity ? [[entity.id, entity] as const] : [])));
}

// stands in for the webview, which may delay a delta, and lose, delay or double a drawn report
function createSimulatedMap(random: Random, flaky: () => boolean) {
  const queue: { deltaJson: Json<WireDelta>; seq: number }[] = [];
  let applying = false;
  let pusher: MapPusher | null = null;

  const confirm = (seq: number) => {
    const roll = flaky() ? random() : 0;

    if (roll > 0.9) return;

    const delay = roll > 0.8 ? 500 + random() * 4000 : 16 + random() * 30;
    setTimeout(() => pusher?.drawn(seq), delay);

    if (roll > 0.75) setTimeout(() => pusher?.drawn(seq), delay + random() * 100);
  };

  const engine = createTestEngine({
    drawn: confirm,
    frameDelay: () => (flaky() ? 16 + random() * 40 : 16),
  });

  const shownView = () => engine.drawn().side.view;

  const apply = () => {
    const next = queue.shift();

    if (!next) {
      applying = false;

      return;
    }

    engine.applyDelta(next.deltaJson, next.seq);
    schedule();
  };

  const schedule = () => {
    if (flaky() && random() < 0.2) {
      setTimeout(apply, random() * 200);

      return;
    }

    apply();
  };

  return {
    drawn: () => drawnEntities(engine.drawn()),
    shownView,
    hides: (entity: WireEntity) =>
      !!entity.shape &&
      !!entity.isDetection &&
      !shownView().detectionsVisible &&
      entity.id !== shownView().selectedId,
    attach: (next: MapPusher) => {
      pusher = next;
    },
    receive: (deltaJson: Json<WireDelta>, seq: number) => {
      queue.push({ deltaJson, seq });

      if (applying) return;

      applying = true;
      schedule();
    },
  };
}

type Pane = {
  ref: { current: null };
  pusher: StoreMapPusher | null;
  map: ReturnType<typeof createSimulatedMap>;
  unsubscribe: () => void;
};

const mounted = new Set<Pane>();

function paneView(): MapViewState {
  const { selectedEntityId, isFollowing } = useSelectionStore.getState();

  return {
    detectionsVisible: useOverlayStore.getState().visualization.detections,
    selectedId: selectedEntityId,
    trackedId: isFollowing && selectedEntityId ? selectedEntityId : null,
  };
}

function loadView(pane: Pane, random: Random, flaky: () => boolean) {
  const map = createSimulatedMap(random, flaky);
  pane.map = map;

  setTimeout(() => {
    if (pane.map !== map || !mounted.has(pane)) return;

    pane.pusher?.stop();
    pane.pusher = createStoreMapPusher(
      (delta, seq) => map.receive(encodeJson(delta), seq),
      paneView(),
    );
    map.attach(pane.pusher);
    pane.pusher.changed();
  }, random() * 300);
}

function mountPane(random: Random, flaky: () => boolean): Pane {
  const ref = { current: null };
  registerMapRef(ref);

  const syncView = () => pane.pusher?.setView(paneView());
  const unsubscribeSelection = useSelectionStore.subscribe(syncView);
  const unsubscribeOverlays = useOverlayStore.subscribe(syncView);

  const pane: Pane = {
    ref,
    pusher: null,
    map: createSimulatedMap(random, flaky),
    unsubscribe: () => {
      unsubscribeSelection();
      unsubscribeOverlays();
    },
  };

  mounted.add(pane);
  loadView(pane, random, flaky);

  return pane;
}

function unmountPane(pane: Pane) {
  unregisterMapRef(pane.ref);
  pane.unsubscribe();
  pane.pusher?.stop();
  mounted.delete(pane);
}

// sectors are a set on the map, so their order carries no meaning
function comparable(entities: Map<string, EntityData | WireEntity>) {
  const entries = [...entities].map(([id, entity]): [string, WireEntity] => [
    id,
    { ...entity, activeSectors: entity.activeSectors && [...entity.activeSectors].sort() },
  ]);

  return sorted(json(entries));
}

function withoutHiddenRays(map: Pane["map"], expected: Map<string, WireEntity>) {
  const parts = new Set(
    [...expected.values()].flatMap((entity) => [
      ...(entity.assemblyOutlineIds ?? []),
      ...(entity.coverageEntityIds ?? []),
      ...(entity.pathPoints ?? []).flatMap((p) => (p.type === "entity" ? [p.entityId] : [])),
    ]),
  );

  const shown = (id: string) => {
    const entity = expected.get(id);

    return !entity || parts.has(id) || !map.hides(entity);
  };

  return {
    drawn: new Map([...map.drawn()].filter(([id]) => shown(id))),
    expected: new Map([...expected].filter(([id]) => shown(id))),
  };
}

function expectedMap() {
  const { entities, detectionEntityIds } = useEntityStore.getState();
  const everything = { detectionsVisible: true, selectedId: null, trackedId: null };
  const full = json(createDeltaBuilder(everything).build(entities, detectionEntityIds));

  expect(full.fullRebuild).toBe(true);

  return new Map(full.entities.map((entity) => [entity.id, entity]));
}

function sorted<T extends [string, unknown]>(entries: T[]): T[] {
  return entries.sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
}

async function runScenario(seed: number) {
  const random = createRandom(seed);
  let flakyMap = true;
  let streaming = false;
  const flaky = () => flakyMap;

  const emit = (entity: Entity, t: EntityChange) => {
    if (t === EntityChange.EntityChangeReplaced) {
      setWorld(entity);
    } else {
      dropFromWorld(entity.id);
    }

    if (streaming) server.stream?.push({ entity, t });
  };

  const startStream = () => {
    streaming = true;
    useEntityStore.getState().startStream();
  };

  // most seek replies are quick, and some are slow, fail, or arrive after the app gave up on them
  server.reply = () => ({
    delay: random() < 0.2 ? 200 + random() * 3000 : 5 + random() * 60,
    fails: random() < 0.05,
    abortable: random() < 0.5,
  });

  if (random() < 0.1) {
    for (let i = 0; i < BRIDGE_CHUNK_SIZE + 100; i++) {
      setWorld(KINDS.track(`bulk${i}`, random));
    }
  }

  const recordingFrom = Date.now();

  // a layout can hold more than one map pane
  const panes = Array.from({ length: random() < 0.3 ? 2 : 1 }, () =>
    random() < 0.5 ? mountPane(random, flaky) : null,
  );

  startStream();

  for (let step = 0; step < 80; step++) {
    const roll = random();

    if (roll < 0.4) {
      emit(randomEntity(random), EntityChange.EntityChangeReplaced);
    } else if (roll < 0.5) {
      const gone = pick(random, [...server.world.values(), randomEntity(random)]);

      const t =
        random() < 0.5 ? EntityChange.EntityChangeExpired : EntityChange.EntityChangeUnobserved;

      emit(gone, t);
    } else if (roll < 0.53) {
      for (let i = 0; i < 30; i++) emit(randomEntity(random), EntityChange.EntityChangeReplaced);
    } else if (roll < 0.56) {
      const target = pick(random, [...useEntityStore.getState().entities.keys(), "missing"]);
      const patch = { geo: create(GeoSpatialComponentSchema, geo(random)) };
      useEntityStore.getState().updateEntity(target, patch);
      const known = server.world.get(target);

      if (known) emit({ ...known, ...patch }, EntityChange.EntityChangeReplaced);
    } else if (roll < 0.58) {
      if (streaming) server.stream?.fail();
    } else if (roll < 0.59) {
      useEntityStore.getState().stopStream();
      streaming = false;
      await vi.advanceTimersByTimeAsync(random() * 500);

      for (let i = 0; i < 3; i++) {
        const gone = pick(random, [...server.world.values(), randomEntity(random)]);
        emit(gone, EntityChange.EntityChangeExpired);
      }

      startStream();
    } else if (roll < 0.62) {
      for (const id of server.world.keys()) dropFromWorld(id);

      useSelectionStore.getState().clearSelection();
      useHistoryStore.getState().goLive();
      useEntityStore.getState().reset();
      startStream();
    } else if (roll < 0.65) {
      showDetections(!useOverlayStore.getState().visualization.detections);
    } else if (roll < 0.7) {
      const ids = [...useEntityStore.getState().entities.keys()];
      useSelectionStore.getState().select(random() < 0.2 ? null : pick(random, [...ids, "e0"]));
    } else if (roll < 0.73) {
      const reloaded = pick(random, panes);

      if (reloaded) loadView(reloaded, random, flaky);
    } else if (roll < 0.75) {
      const slot = Math.floor(random() * panes.length);
      const closed = panes[slot];

      if (closed) unmountPane(closed);

      panes[slot] = random() < 0.8 ? mountPane(random, flaky) : null;
    } else if (roll < 0.78) {
      pick(random, panes)?.pusher?.drawn(Math.floor(random() * 50));
    } else if (roll < 0.86) {
      await settle();
    } else if (roll < 0.91) {
      const history = useHistoryStore.getState();
      history.seek(recordingFrom + random() * (Date.now() - recordingFrom));
    } else if (roll < 0.93) {
      useHistoryStore.getState().goLive();
    } else if (roll < 0.96) {
      useHistoryStore.getState().togglePlay();
    } else if (roll < 0.97) {
      useHistoryStore.getState().setSpeed(pick(random, SPEEDS));
    }

    const jump = random() < 0.03 ? 1000 + random() * 8000 : random() * 60;
    await vi.advanceTimersByTimeAsync(jump);
  }

  async function settle() {
    const wasFlaky = flakyMap;
    flakyMap = false;

    useHistoryStore.getState().pause();

    await vi.advanceTimersByTimeAsync(12_000);

    const { entities, historyAt } = useEntityStore.getState();
    const { anchor } = useHistoryStore.getState();

    expect(historyAt === null, "the map is live exactly when the timeline is").toBe(
      anchor === null,
    );

    if (historyAt === null) {
      expect(sorted([...entities]), "store equals the engine").toEqual(sorted([...server.world]));
    } else {
      expect(sorted([...entities]), "store shows the recorded instant").toEqual(
        sorted([...recordedAt(historyAt)]),
      );
      expect(sorted([...getLiveEntities()]), "live world equals the engine").toEqual(
        sorted([...server.world]),
      );
    }

    for (const pane of panes) {
      if (!pane) continue;

      const expected = expectedMap();
      const onMap = pane.map.drawn();
      const held = new Map([...expected].filter(([id]) => onMap.has(id)));

      expect(pane.map.shownView(), "map shows the pane's view").toEqual(paneView());
      expect(comparable(onMap), "map holds only current state").toEqual(comparable(held));

      const { drawn, expected: shown } = withoutHiddenRays(pane.map, expected);

      expect(comparable(drawn), "map draws the store").toEqual(comparable(shown));
    }

    flakyMap = wasFlaky;
  }

  panes[0] ??= mountPane(random, flaky);
  useHistoryStore.getState().goLive();

  const updateHiddenRays = async () => {
    showDetections(false);
    useSelectionStore.getState().clearSelection();
    emit(KINDS.camera("cam1", random), EntityChange.EntityChangeReplaced);

    for (const id of ["cov1", "cov1", "e0", "e0"]) {
      emit(KINDS.ray(id, random), EntityChange.EntityChangeReplaced);
      await vi.advanceTimersByTimeAsync(300);
    }

    await settle();
  };

  await updateHiddenRays();
  showDetections(true);
  await settle();
  await updateHiddenRays();
  useSelectionStore.getState().select("e0");
  await settle();
}

function showDetections(detections: boolean) {
  const overlays = useOverlayStore.getState();

  if (overlays.visualization.detections !== detections)
    overlays.toggle("visualization", "detections");
}

beforeEach(() => {
  vi.useFakeTimers();
  server.world.clear();
  server.recorded.length = 0;
  server.stream = null;
  useHistoryStore.setState({ anchor: null, speed: 10, min: null });
  useEntityStore.getState().reset();
  useSelectionStore.getState().clearSelection();
  showDetections(false);
});

afterEach(() => {
  for (const pane of mounted) unmountPane(pane);

  useHistoryStore.getState().goLive();
  useEntityStore.getState().reset();
  vi.useRealTimers();
});

describe("a delta the map fails to apply", () => {
  const stops: (() => void)[] = [];

  afterEach(() => {
    for (const stop of stops.splice(0)) stop();
  });

  function mountMap(send: (delta: WireDelta, seq: number) => WireDelta) {
    let pusher: StoreMapPusher | null = null;

    const engine = createTestEngine({
      drawn: (seq) => pusher?.drawn(seq),
      failed: (seq) => pusher?.rebuild(seq),
    });

    pusher = createStoreMapPusher(
      (delta, seq) => engine.applyDelta(encodeJson(send(json(delta), seq)), seq),
      NO_VIEW,
    );
    stops.push(pusher.stop);
    pusher.changed();

    return () => drawnEntities(engine.drawn());
  }

  const broken = (delta: WireDelta, entities: (WireEntity | null)[]) =>
    JSON.parse(JSON.stringify({ ...delta, entities }));

  const silenceErrors = () => {
    const errors = vi.spyOn(console, "error").mockImplementation(() => {});
    stops.push(() => errors.mockRestore());

    return errors;
  };

  it("drops it, logs it, and redraws the map well before the silence timeout", async () => {
    const random = createRandom(11);

    for (const id of ["t1", "t2", "t3"]) server.world.set(id, KINDS.track(id, random));

    useEntityStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(1000);

    const errors = silenceErrors();
    let dropped: number | null = null;

    const map = mountMap((delta, seq) => {
      const updatesT2 = delta.entities.some((entity) => entity.id === "t2");

      if (dropped !== null || delta.fullRebuild || !updatesT2) return delta;

      dropped = seq;

      return broken(delta, [null, ...delta.entities]);
    });

    await vi.advanceTimersByTimeAsync(100);
    server.stream?.push({
      entity: KINDS.track("t2", random),
      t: EntityChange.EntityChangeReplaced,
    });
    await vi.advanceTimersByTimeAsync(100);

    expect(dropped, "the update of t2 reached the map broken").not.toBeNull();
    expect(errors).toHaveBeenCalledWith("[map] dropped delta", dropped, expect.any(TypeError));
    expect(comparable(map()), "the map redrew t2 at once").toEqual(comparable(expectedMap()));

    server.stream?.push({
      entity: KINDS.track("t3", random),
      t: EntityChange.EntityChangeReplaced,
    });
    await vi.advanceTimersByTimeAsync(100);

    expect(comparable(map()), "the map keeps updating").toEqual(comparable(expectedMap()));
  });

  it("recovers from a failure in a later chunk of a large load", async () => {
    const random = createRandom(13);

    for (let i = 0; i < 5600; i++) server.world.set(`track${i}`, KINDS.track(`track${i}`, random));

    useEntityStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(1000);

    const errors = silenceErrors();
    let corrupted = false;

    const map = mountMap((delta) => {
      if (corrupted || delta.entities.length < BRIDGE_CHUNK_SIZE) return delta;

      corrupted = true;

      return broken(
        delta,
        delta.entities.map((entity, index) => (index === 3000 ? null : entity)),
      );
    });

    await vi.advanceTimersByTimeAsync(100);

    expect(corrupted, "the first chunk of the load reached the map broken").toBe(true);
    expect(errors).toHaveBeenCalledOnce();
    expect(comparable(map())).toEqual(comparable(expectedMap()));
  });
});

describe("a rebuild larger than one bridge chunk", () => {
  const FRAME_SIZE = 300;
  // two full bridge chunks and a short one, which the map splits again into unequal parts
  const LIVE_SIZE = 12_345;
  const stops: (() => void)[] = [];

  afterEach(() => {
    for (const stop of stops.splice(0)) stop();
  });

  type Render = { seq: number; positions: Map<string, EntityData["position"]> };

  // Samples how many entities the map draws at every frame and whenever a delta is on its way, and counts
  // deltas sent from inside the send before them, which happens only when the map applies a whole bridge
  // chunk in the task that brought it.
  function connectMap() {
    const held: number[] = [];
    const renders: Render[] = [];
    const sent: number[] = [];
    let sending = false;
    let nested = 0;
    let pusher: StoreMapPusher | null = null;

    const engine = createTestEngine({
      drawn: (seq) => pusher?.drawn(seq),
      published: (state) => {
        const entities = drawnEntities(state);
        held.push(entities.size);
        renders.push({
          seq: sent.at(-1)!,
          positions: new Map([...entities].map(([id, entity]) => [id, entity.position])),
        });
      },
    });

    pusher = createStoreMapPusher((delta, seq) => {
      if (sending) nested++;

      held.push(drawnEntities(engine.drawn()).size);
      sent.push(seq);
      sending = true;
      engine.applyDelta(encodeJson(delta), seq);
      sending = false;
    }, NO_VIEW);
    stops.push(pusher.stop);
    pusher.changed();

    return { held, renders, sent, nested: () => nested };
  }

  // a reconnect while rewound refills the live world unseen, so back to live rebuilds all of it
  async function goLiveAfterReconnectWhileRewound() {
    const random = createRandom(17);

    for (let i = 0; i < FRAME_SIZE; i++) setWorld(KINDS.track(`track${i}`, random));

    const rewindTo = Date.now();
    await vi.advanceTimersByTimeAsync(2000);

    for (let i = FRAME_SIZE; i < LIVE_SIZE; i++) setWorld(KINDS.track(`track${i}`, random));

    useEntityStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(1000);
    useHistoryStore.getState().seek(rewindTo);
    await vi.advanceTimersByTimeAsync(1000);

    const map = connectMap();
    await vi.advanceTimersByTimeAsync(1000);
    server.stream?.fail();
    await vi.advanceTimersByTimeAsync(2000);

    map.held.length = 0;
    map.sent.length = 0;
    useHistoryStore.getState().goLive();
    await vi.advanceTimersByTimeAsync(1000);

    return { random, ...map };
  }

  it("keeps the old world until the new one is whole, then switches once", async () => {
    const { held, sent, nested } = await goLiveAfterReconnectWhileRewound();
    const changes = held.filter((size, index) => size !== held[index - 1]);

    expect(sent, "the rebuild crossed the bridge in three chunks").toHaveLength(3);
    expect(nested(), "each chunk finished in a later task than it arrived").toBe(0);
    expect(changes).toEqual([FRAME_SIZE, LIVE_SIZE]);
  });

  it("draws an update after the rebuild in the render that applies it", async () => {
    const { random, renders, sent } = await goLiveAfterReconnectWhileRewound();
    const before = renders.at(-1)!.positions.get("track7");
    const moved = KINDS.track("track7", random);

    setWorld(moved);
    server.stream?.push({ entity: moved, t: EntityChange.EntityChangeReplaced });
    await vi.advanceTimersByTimeAsync(100);

    const stored = transformEntity(useEntityStore.getState().entities.get("track7")!)?.position;
    const applied = renders.find((render) => render.seq === sent.at(-1));

    expect(stored).not.toEqual(before);
    expect(applied?.positions.get("track7")).toEqual(stored);
  });
});

describe("map timing", () => {
  const FRAME_MS = 16;

  async function connectMap(random: Random) {
    for (const id of ["t1", "t2"]) server.world.set(id, KINDS.track(id, random));

    server.world.set("cam1", KINDS.camera("cam1", random));
    server.world.set("cov1", KINDS.cone("cov1", random));
    server.world.set("fp1", KINDS.focal("fp1", random));

    const pushes: string[][] = [];

    const pusher: MapPusher = createStoreMapPusher((delta, seq) => {
      pushes.push(delta.entities.map((sent) => sent.id).sort());
      setTimeout(() => pusher.drawn(seq), 0);
    }, NO_VIEW);

    pusher.changed();

    useEntityStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(1000);
    pushes.length = 0;

    return { pushes, pusher };
  }

  const send = (entity: Entity) =>
    server.stream?.push({ entity, t: EntityChange.EntityChangeReplaced });

  it("draws a track, a camera and its cone that move together in one push", async () => {
    const random = createRandom(11);
    const { pushes, pusher } = await connectMap(random);

    send(KINDS.cone("cov1", random));
    send(KINDS.track("t2", random));
    send(KINDS.camera("cam1", random));
    await vi.advanceTimersByTimeAsync(300);
    pusher.stop();

    expect(pushes).toEqual([["cam1", "cov1", "t2"]]);
  });

  it("updates the track list on its own slower timer", async () => {
    const random = createRandom(13);
    const { pushes, pusher } = await connectMap(random);
    const listed = () => useEntityStore.getState().tracks.map((listedTrack) => listedTrack.id);

    send(KINDS.track("t3", random));
    await vi.advanceTimersByTimeAsync(FRAME_MS);

    expect(pushes).toEqual([["t3"]]);
    expect(listed()).toEqual(["t1", "t2"]);

    await vi.advanceTimersByTimeAsync(500);
    pusher.stop();

    expect(listed()).toEqual(["t1", "t2", "t3"]);
  });
});

describe("store to map", () => {
  it.each(Array.from({ length: 1000 }, (_, i) => i + 1))(
    "keeps the map in step with the store (seed %i)",
    async (seed) => {
      await runScenario(seed);
    },
  );
});

describe("hidden detections", () => {
  // inserted in an order that does not sort, so no step can lean on id order
  const RAYS = ["ray-k", "ray-c", "ray-x"];
  const SHOWN: MapViewState = { detectionsVisible: true, selectedId: null, trackedId: null };

  // every step moves both ends of the line by a different amount, so each step has its own centroid
  const ray = (id: string, step: number) => {
    const offset = RAYS.indexOf(id) * 0.037;

    return create(EntitySchema, {
      id,
      detection: { detectorEntityId: "cam1" },
      shape: {
        geometry: {
          planar: {
            plane: {
              case: "line" as const,
              value: {
                points: [
                  { latitude: 70.31 + offset + step * 0.013, longitude: 23.77 + step * 0.002 },
                  { latitude: 70.44 + step * 0.021, longitude: 24.05 + offset + step * 0.007 },
                ],
              },
            },
          },
        },
      },
    });
  };

  const track = (step: number) =>
    create(EntitySchema, {
      id: "t1",
      geo: { latitude: 69.87 + step * 0.011, longitude: 25.42 - step * 0.004, altitude: 120 },
      symbol: { milStd2525C: "SHAPMF----" },
      track: {},
    });

  const cameraCovering = (coverageId: string) =>
    create(EntitySchema, {
      id: "cam1",
      geo: { latitude: 70.18, longitude: 24.93, altitude: 0 },
      symbol: { milStd2525C: "SFGPES----" },
      sensor: { coverage: [coverageId] },
    });

  const update = (entity: Entity) => {
    server.world.set(entity.id, entity);
    server.stream?.push({ entity, t: EntityChange.EntityChangeReplaced });
  };

  const storePosition = (id: string) =>
    transformEntity(useEntityStore.getState().entities.get(id)!)?.position;

  type Render = { view: MapViewState; positions: Map<string, EntityData["position"]> };

  // the real pusher feeding the real map engine, with each frame recorded as deck would draw it
  async function connectMap(view: MapViewState) {
    for (const id of RAYS) server.world.set(id, ray(id, 1));

    server.world.set("t1", track(1));
    useEntityStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(100);

    const sent: string[] = [];
    const renders: Render[] = [];
    let pusher: StoreMapPusher | null = null;

    const engine = createTestEngine({
      drawn: (seq) => pusher?.drawn(seq),
      published: (state) => {
        const entities = drawnEntities(state);
        const positions = new Map([...entities].map(([id, entity]) => [id, entity.position]));
        renders.push({ view: state.side.view, positions });
      },
    });

    pusher = createStoreMapPusher((delta, seq) => {
      sent.push(...delta.entities.map((entity) => entity.id));
      engine.applyDelta(encodeJson(delta), seq);
    }, view);
    pusher.changed();

    await vi.advanceTimersByTimeAsync(500);

    return { pusher, sent, renders };
  }

  async function moveEverything(steps: number[]) {
    for (const step of steps) {
      for (const id of RAYS) update(ray(id, step));

      update(track(step));
      await vi.advanceTimersByTimeAsync(40);
    }

    await vi.advanceTimersByTimeAsync(500);
  }

  const raysIn = (ids: string[]) => ids.filter((id) => RAYS.includes(id));

  const positionsOf = (positions: Map<string, EntityData["position"]>, ids: string[]) =>
    ids.map((id) => [id, positions.get(id)]);

  const storePositionsOf = (ids: string[]) => ids.map((id) => [id, storePosition(id)]);

  it("never sends an update of a hidden detection", async () => {
    const { pusher, sent } = await connectMap(NO_VIEW);

    await moveEverything([2, 3, 4]);
    pusher.stop();

    expect(raysIn(sent)).toEqual([]);
    expect(sent.filter((id) => id === "t1")).toHaveLength(4);
  });

  it("shows detections switched on at their current positions in the first frame", async () => {
    const { pusher, renders } = await connectMap(SHOWN);

    pusher.setView(NO_VIEW);
    await moveEverything([2, 3]);
    pusher.setView(SHOWN);
    await vi.advanceTimersByTimeAsync(500);
    pusher.stop();

    const shownAgain = renders.findLast((render) => !render.view.detectionsVisible)!;
    const firstShown = renders[renders.indexOf(shownAgain) + 1]!;

    expect(firstShown.view).toEqual(SHOWN);
    expect(positionsOf(firstShown.positions, RAYS)).toEqual(storePositionsOf(RAYS));
  });

  it("shows a selected hidden detection at its current position, and hides it again", async () => {
    const { pusher, sent, renders } = await connectMap(NO_VIEW);
    const selected = { ...NO_VIEW, selectedId: "ray-c" };

    await moveEverything([2, 3]);
    pusher.setView(selected);
    await vi.advanceTimersByTimeAsync(500);

    const firstSelected = renders.find((render) => render.view.selectedId === "ray-c")!;

    expect(positionsOf(firstSelected.positions, ["ray-c"])).toEqual(storePositionsOf(["ray-c"]));
    expect(raysIn(sent)).toEqual(["ray-c"]);

    pusher.setView(NO_VIEW);
    await vi.advanceTimersByTimeAsync(500);
    pusher.stop();

    expect(renders.at(-1)!.view).toEqual(NO_VIEW);
  });

  it("sends a hidden detection in the same delta as the entity that draws it as a part", async () => {
    const { pusher, sent, renders } = await connectMap(NO_VIEW);

    await moveEverything([2, 3]);
    update(cameraCovering("ray-x"));
    await vi.advanceTimersByTimeAsync(500);
    pusher.stop();

    const firstWithCamera = renders.find((render) => render.positions.has("cam1"))!;

    expect(positionsOf(firstWithCamera.positions, ["ray-x"])).toEqual(storePositionsOf(["ray-x"]));
    expect(raysIn(sent)).toEqual(["ray-x"]);
  });
});
