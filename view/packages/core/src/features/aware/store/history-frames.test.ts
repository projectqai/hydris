import { clone, create } from "@bufbuild/protobuf";
import { type Timestamp, timestampFromMs, timestampMs } from "@bufbuild/protobuf/wkt";
import type { Entity } from "@projectqai/proto/world";
import {
  DetectionComponentSchema,
  EntityChange,
  EntitySchema,
  GeoSpatialComponentSchema,
  TaskableComponentSchema,
  TaskExecutionComponentSchema,
  TaskExecutionState,
} from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

const watchEntities = vi.fn();
const getEntity = vi.fn();
const snapshot = vi.fn();
const toastSuccess = vi.fn();

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: {
    watchEntities: (...args: unknown[]) => watchEntities(...args),
    getLocalNode: () => new Promise(() => {}),
    getEntity: (...args: unknown[]) => getEntity(...args),
  },
  historyClient: {
    // Paused, a replay sends the world at the instant once. Playing, it stays open until closed.
    replay: (req: { speed?: number }, options?: { signal?: AbortSignal }) => ({
      async *[Symbol.asyncIterator]() {
        if (req.speed === 0) yield await snapshot(req, options);
        else await new Promise((resolve) => options?.signal?.addEventListener("abort", resolve));
      },
    }),
    range: () => new Promise(() => {}),
    histogram: () => new Promise(() => {}),
  },
}));

vi.mock("@hydris/ui/lib/sonner", () => ({
  toast: {
    success: (...args: unknown[]) => toastSuccess(...args),
    error: vi.fn(),
    dismiss: vi.fn(),
    info: vi.fn(),
  },
}));

import { toastOutcome } from "../../../lib/api/task-outcomes";
import { getLiveEntity, onEntityDeleted, useEntityStore } from "./entity-store";
import { useHistoryStore } from "./history-store";
import { selectEditingEntityId, selectPlacement, useMapModeStore } from "./map-mode-store";
import { useSelectionStore } from "./selection-store";

const NOW = Date.UTC(2026, 10, 16, 14, 37, 12);
const MIN = 60_000;

const Replaced = EntityChange.EntityChangeReplaced;
const Expired = EntityChange.EntityChangeExpired;

type StreamEvent = { entity?: Entity; t: EntityChange };

function makeStream() {
  const queue: StreamEvent[] = [];

  let waiting: {
    resolve: (r: IteratorResult<StreamEvent>) => void;
    reject: (e: Error) => void;
  } | null = null;

  const iterator: AsyncIterableIterator<StreamEvent> = {
    [Symbol.asyncIterator]() {
      return this;
    },
    next() {
      const event = queue.shift();

      if (event) return Promise.resolve({ value: event, done: false });

      return new Promise((resolve, reject) => {
        waiting = { resolve, reject };
      });
    },
  };

  const push = (entity: Entity, t: EntityChange = Replaced) => {
    const event = { entity, t };

    if (!waiting) {
      queue.push(event);

      return;
    }

    waiting.resolve({ value: event, done: false });
    waiting = null;
  };

  const start = () => {
    if (waiting) waiting.resolve({ value: { t: EntityChange.EntityChangeInvalid }, done: false });
    else queue.push({ t: EntityChange.EntityChangeInvalid });

    waiting = null;
  };

  const fail = () => {
    waiting?.reject(new Error("stream lost"));
    waiting = null;
  };

  return { iterator, push, start, fail };
}

type Stream = ReturnType<typeof makeStream>;

const streams: Stream[] = [];

function openStreams() {
  watchEntities.mockImplementation(() => {
    const stream = makeStream();
    streams.push(stream);

    return stream.iterator;
  });
}

const latestStream = () => streams.at(-1)!;

async function connect(...entities: Entity[]) {
  useEntityStore.getState().startStream();
  await vi.advanceTimersByTimeAsync(0);
  latestStream().start();

  for (const entity of entities) latestStream().push(entity);

  await vi.advanceTimersByTimeAsync(20);
}

async function live(entity: Entity, t: EntityChange = Replaced) {
  latestStream().push(entity, t);
  await vi.advanceTimersByTimeAsync(20);
}

async function reconnect() {
  latestStream().fail();
  await vi.advanceTimersByTimeAsync(250);
}

// the recorded world: every version of every entity, as the engine keeps it
const recording: { id: string; at: number; entity: Entity | null }[] = [];

function recordAt(at: number, ...entities: Entity[]) {
  for (const entity of entities) recording.push({ id: entity.id, at, entity });
}

function recordGone(at: number, id: string) {
  recording.push({ id, at, entity: null });
}

// a snapshot clamps to the recorded range and answers with newly decoded objects
function servedAt(at: number) {
  const times = recording.map((version) => version.at);

  return Math.min(Math.max(at, Math.min(...times)), Math.max(...times));
}

function worldAt(at: number): Entity[] {
  const latest = new Map<string, Entity | null>();

  for (const version of [...recording].sort((a, b) => a.at - b.at)) {
    if (version.at <= at) latest.set(version.id, version.entity);
  }

  return [...latest.values()].flatMap((entity) => (entity ? [clone(EntitySchema, entity)] : []));
}

type Request = {
  at: number;
  // the reply arrives; its frame lands with the next animation frame
  arrive: () => Promise<void>;
  answer: () => Promise<void>;
  fail: (reason: string) => Promise<void>;
};

const requests: Request[] = [];

function answerFromRecording() {
  snapshot.mockImplementation(({ at }: { at: Timestamp }) => {
    const requested = timestampMs(at);

    return new Promise((resolve, reject) => {
      const arrive = async () => {
        const served = servedAt(requested);

        resolve({ at: timestampFromMs(served), entities: worldAt(served) });
        await vi.advanceTimersByTimeAsync(0);
      };

      requests.push({
        at: requested,
        arrive,
        answer: async () => {
          await arrive();
          await vi.advanceTimersByTimeAsync(20);
        },
        fail: async (reason) => {
          reject(new Error(reason));
          await vi.advanceTimersByTimeAsync(20);
        },
      });
    });
  });
}

async function seek(at: number) {
  useHistoryStore.getState().seek(at);
  await vi.advanceTimersByTimeAsync(0);

  return requests.at(-1)!;
}

async function seekAndShow(at: number) {
  await (await seek(at)).answer();
}

async function goLive() {
  useHistoryStore.getState().goLive();
  await vi.advanceTimersByTimeAsync(20);
}

const shown = () => useEntityStore.getState();
const shownIds = () => [...shown().entities.keys()].sort();

function track(id: string, fresh: number, lat: number, lng: number, label = id): Entity {
  return create(EntitySchema, {
    id,
    label,
    geo: { latitude: lat, longitude: lng, altitude: 140 },
    symbol: { milStd2525C: "SHGPU-----" },
    track: {},
    lifetime: { fresh: timestampFromMs(fresh) },
  });
}

function startEdit(id: string) {
  useMapModeStore.getState().enter({
    kind: "edit",
    entityId: id,
    shape: {
      kind: "range",
      points: [
        { type: "coordinate", position: { lat: 69.71, lng: 18.93 } },
        { type: "coordinate", position: { lat: 69.66, lng: 19.02 } },
      ],
    },
  });
}

beforeEach(() => {
  vi.useFakeTimers({
    now: NOW,
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "performance"],
  });
  streams.length = 0;
  recording.length = 0;
  requests.length = 0;
  watchEntities.mockReset();
  getEntity.mockReset();
  snapshot.mockReset();
  toastSuccess.mockReset();
  openStreams();
  answerFromRecording();
  useEntityStore.getState().reset();
  useSelectionStore.getState().clearSelection();
  useMapModeStore.setState(useMapModeStore.getInitialState(), true);
  useHistoryStore.setState({ anchor: null, speed: 10, windowId: "15m", min: null });
});

afterEach(() => {
  useHistoryStore.getState().goLive();
  useEntityStore.getState().reset();
  vi.useRealTimers();
});

describe("seeking", () => {
  it("keeps the object of an entity that did not change between two instants", async () => {
    const mast = track("mast-3", NOW - 40 * MIN, 69.68, 18.94, "Mast 3");

    recordAt(NOW - 40 * MIN, mast, track("k-12", NOW - 40 * MIN, 69.71, 19.03));
    recordAt(NOW - 25 * MIN, track("k-12", NOW - 25 * MIN, 69.74, 19.11));
    await connect();

    await seekAndShow(NOW - 31 * MIN);
    const mastShown = shown().entities.get("mast-3");
    const trackShown = shown().entities.get("k-12");
    await seekAndShow(NOW - 22 * MIN);

    expect(shown().entities.get("mast-3"), "unchanged mast keeps its object").toBe(mastShown);
    expect(shown().entities.get("k-12")).not.toBe(trackShown);
    expect(shown().entities.get("k-12")?.geo?.latitude).toBe(69.74);
  });

  it("shows a version that lost a component at the same fresh", async () => {
    const fresh = NOW - 33 * MIN;
    const withDetection = track("d-7", fresh, 69.7, 19.2);
    withDetection.detection = create(DetectionComponentSchema, { detectorEntityId: "radar-2" });

    recordAt(NOW - 33 * MIN, withDetection);
    recordAt(NOW - 29 * MIN, track("d-7", fresh, 69.7, 19.2));
    await connect();

    await seekAndShow(NOW - 31 * MIN);
    expect(shown().entities.get("d-7")?.detection).toBeDefined();

    await seekAndShow(NOW - 27 * MIN);
    expect(shown().entities.get("d-7")?.detection, "the expired component is gone").toBeUndefined();
  });

  it("updates the shown world in place, without a full clear", async () => {
    recordAt(NOW - 40 * MIN, track("k-12", NOW - 40 * MIN, 69.71, 19.03));
    await connect(track("k-12", NOW - MIN, 69.9, 19.4), track("live-4", NOW - MIN, 69.5, 18.7));
    const liveWorld = shown().entities;

    await seekAndShow(NOW - 31 * MIN);

    expect(shown().entities, "the shown Map keeps its identity").toBe(liveWorld);
    expect(shown().lastChange.fullClear).toBeUndefined();
    expect(shownIds()).toEqual(["k-12"]);
  });

  it("shows exactly what the engine served, across an import and a lifetime lapse", async () => {
    const IMPORT_FROM = NOW - 3 * 24 * 60 * MIN;
    const RECORDING_FROM = NOW - 50 * MIN;

    recordAt(IMPORT_FROM, track("imp-1", IMPORT_FROM, 70.21, 21.07, "Imported"));
    recordAt(IMPORT_FROM + 7 * MIN, track("imp-1", IMPORT_FROM + 7 * MIN, 70.24, 21.13));
    recordGone(IMPORT_FROM + 9 * MIN, "imp-1");
    recordAt(RECORDING_FROM, track("lapse-5", RECORDING_FROM, 69.81, 19.52, "Lapsing"));
    recordAt(RECORDING_FROM, track("mast-3", RECORDING_FROM, 69.68, 18.94));
    recordGone(NOW - 38 * MIN, "lapse-5");
    recordAt(NOW - 17 * MIN, track("lapse-5", NOW - 17 * MIN, 69.83, 19.57, "Lapsing again"));
    recordAt(NOW - 2 * MIN, track("mast-3", NOW - 2 * MIN, 69.69, 18.97));
    await connect(track("mast-3", NOW, 69.7, 18.99));

    const instants = [
      NOW - 44 * MIN,
      IMPORT_FROM - 13 * MIN,
      IMPORT_FROM + 8 * MIN,
      NOW - 29 * MIN,
      IMPORT_FROM + 3 * MIN,
      NOW - 9 * MIN,
      NOW - 39 * MIN,
    ];

    for (const at of instants) {
      await seekAndShow(at);

      const served = servedAt(at);

      expect(shown().historyAt, `instant shown for ${at}`).toBe(served);
      expect(
        [...shown().entities.values()].sort((a, b) => (a.id < b.id ? -1 : 1)),
        `world shown for ${at}`,
      ).toEqual(worldAt(served).sort((a, b) => (a.id < b.id ? -1 : 1)));
    }
  });
});

describe("the lists", () => {
  const listed = () => ({
    tracks: shown()
      .tracks.map((entity) => `${entity.id}@${entity.geo?.latitude}`)
      .sort(),
    detections: shown()
      .detections.map((entity) => entity.id)
      .sort(),
  });

  function detected(id: string, fresh: number, lat: number, lng: number) {
    const entity = track(id, fresh, lat, lng);
    entity.detection = create(DetectionComponentSchema, { detectorEntityId: "radar-2" });

    return entity;
  }

  beforeEach(async () => {
    recordAt(NOW - 40 * MIN, track("k-12", NOW - 40 * MIN, 69.71, 19.03));
    recordAt(NOW - 26 * MIN, detected("d-7", NOW - 26 * MIN, 69.64, 19.21));
    await connect(track("k-12", NOW - MIN, 69.9, 19.4), detected("d-3", NOW - MIN, 69.52, 18.77));
    await vi.advanceTimersByTimeAsync(500);
  });

  const LIVE = { tracks: ["d-3@69.52", "k-12@69.9"], detections: ["d-3"] };
  const RECORDED = { tracks: ["d-7@69.64", "k-12@69.71"], detections: ["d-7"] };

  it("show a recorded instant with the frame that shows it", async () => {
    expect(listed()).toEqual(LIVE);

    // past the end of the recording: the engine serves its last instant
    await seekAndShow(NOW - 19 * MIN);

    expect(shown().historyAt).toBe(NOW - 26 * MIN);
    expect(listed(), "lists of the served instant").toEqual(RECORDED);
  });

  it("show the live world again on going live", async () => {
    await seekAndShow(NOW - 19 * MIN);
    await vi.advanceTimersByTimeAsync(500);
    expect(listed()).toEqual(RECORDED);

    await goLive();

    expect(listed(), "lists of the live world").toEqual(LIVE);
  });

  it("follow the live stream on their own interval", async () => {
    await live(track("k-12", NOW, 69.93, 19.44));

    expect(listed().tracks, "not yet").toContain("k-12@69.9");

    await vi.advanceTimersByTimeAsync(500);

    expect(listed().tracks).toContain("k-12@69.93");
  });
});

describe("between a reply and the frame that shows it", () => {
  it("an optimistic edit does not reach the recorded instant", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    await connect(track("k-12", NOW - 45 * MIN, 69.71, 19.03));

    await (await seek(NOW - 30 * MIN)).arrive();
    useEntityStore.getState().updateEntity("k-12", {
      geo: create(GeoSpatialComponentSchema, { latitude: 69.93, longitude: 19.48, altitude: 0 }),
    });
    await vi.advanceTimersByTimeAsync(20);

    expect(shown().historyAt).toBe(NOW - 45 * MIN);
    expect(shown().entities.get("k-12")?.geo?.latitude, "the recorded position").toBe(69.71);
  });

  it("a reconnect does not empty the recorded instant", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    await connect(track("k-12", NOW - 45 * MIN, 69.71, 19.03), track("a-1", NOW, 69.5, 18.7));

    await (await seek(NOW - 30 * MIN)).arrive();
    useEntityStore.getState().stopStream();
    useEntityStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(20);

    expect(shown().historyAt).toBe(NOW - 45 * MIN);
    expect(shownIds()).toEqual(["k-12"]);
  });
});

describe("selection, edits and deletes while rewound", () => {
  it("keeps the selection, the edit and the placement on a seek to before the entity existed", async () => {
    const tower = track("tower-9", NOW - 5 * MIN, 69.61, 18.88);

    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    recordAt(NOW - 5 * MIN, track("rb-2", NOW - 5 * MIN, 69.66, 19.01), tower);
    await connect(track("rb-2", NOW - 5 * MIN, 69.66, 19.01), tower);
    useSelectionStore.getState().select("rb-2");
    const deleted = vi.fn();
    onTestFinished(onEntityDeleted("rb-2", deleted));

    // going from live to a recorded instant ends an edit or placement, so both start rewound
    await seekAndShow(NOW - 5 * MIN);
    startEdit("rb-2");
    await seekAndShow(NOW - 30 * MIN);

    expect(shownIds()).toEqual(["k-12"]);
    expect(useSelectionStore.getState().selectedEntityId).toBe("rb-2");
    expect(selectEditingEntityId(useMapModeStore.getState())).toBe("rb-2");
    expect(deleted).not.toHaveBeenCalled();

    useMapModeStore.getState().exit("edit");
    await seekAndShow(NOW - 5 * MIN);
    useMapModeStore.getState().enter({ kind: "placement", entity: tower });
    await seekAndShow(NOW - 40 * MIN);

    expect(shownIds()).toEqual(["k-12"]);
    expect(selectPlacement(useMapModeStore.getState())?.entity.id).toBe("tower-9");
  });

  it("back to live clears a selection the engine deleted while rewound, not one that only left", async () => {
    recordAt(
      NOW - 45 * MIN,
      track("k-12", NOW - 45 * MIN, 69.71, 19.03),
      track("a-1", NOW - 45 * MIN, 69.46, 18.62),
    );
    await connect(track("a-1", NOW - MIN, 69.5, 18.7), track("b-2", NOW - MIN, 69.52, 18.75));
    useSelectionStore.getState().select("a-1");
    const deleted = vi.fn();
    onTestFinished(onEntityDeleted("a-1", deleted));

    await seekAndShow(NOW - 30 * MIN);
    await live(track("a-1", NOW, 69.5, 18.7), Expired);

    expect(useSelectionStore.getState().selectedEntityId, "kept while rewound").toBe("a-1");

    await goLive();

    expect(useSelectionStore.getState().selectedEntityId).toBeNull();
    expect(deleted).toHaveBeenCalledOnce();

    useSelectionStore.getState().select("k-12");
    await seekAndShow(NOW - 30 * MIN);
    await goLive();

    expect(useSelectionStore.getState().selectedEntityId, "k-12 is not live but not deleted").toBe(
      "k-12",
    );
  });

  it("back to live brings every live change in one step", async () => {
    recordAt(
      NOW - 45 * MIN,
      track("k-12", NOW - 45 * MIN, 69.71, 19.03),
      track("a-1", NOW - 45 * MIN, 69.38, 18.52),
    );
    await connect(track("a-1", NOW - MIN, 69.5, 18.7), track("b-2", NOW - MIN, 69.52, 18.75));
    const liveWorld = shown().entities;

    await seekAndShow(NOW - 30 * MIN);
    await live(track("x-5", NOW, 69.44, 18.61));
    await live(track("a-1", NOW, 69.47, 18.66));
    await live(track("b-2", NOW, 69.52, 18.75), Expired);

    expect(shownIds(), "the live stream does not reach the shown world").toEqual(["a-1", "k-12"]);
    expect(shown().entities.get("a-1")?.geo?.latitude).toBe(69.38);

    const before = shown().lastChange.version;
    await goLive();
    const change = shown().lastChange;

    expect(shown().historyAt).toBeNull();
    expect(shown().entities).toBe(liveWorld);
    expect(shownIds()).toEqual(["a-1", "x-5"]);
    expect(shown().entities.get("a-1")?.geo?.latitude).toBe(69.47);
    expect(change.version, "one change").toBe(before + 1);
    expect(change.fullClear).toBeUndefined();
    expect([...change.updatedIds].sort()).toEqual(["a-1", "x-5"]);
    expect([...change.deletedIds]).toEqual(["b-2"]);
    expect([...change.leftIds]).toEqual(["k-12"]);
  });

  it("shows a task result that arrives while rewound", async () => {
    const RUN_AT = NOW - 30_000;

    const scan = (fresh: number, state?: TaskExecutionState) =>
      create(EntitySchema, {
        id: "scan-4",
        lifetime: { fresh: timestampFromMs(fresh) },
        taskable: create(TaskableComponentSchema, { label: "Scan" }),
        ...(state !== undefined && {
          taskExecution: create(TaskExecutionComponentSchema, { state, reason: "sweep east" }),
        }),
      });

    recordAt(NOW - 45 * MIN, scan(NOW - 45 * MIN));
    await connect(scan(RUN_AT - MIN));
    toastOutcome("scan-4", { label: "Scan", since: timestampFromMs(RUN_AT - MIN) });
    await live(scan(RUN_AT, TaskExecutionState.TaskExecutionStatePending));

    await seekAndShow(NOW - 30 * MIN);
    await live(scan(RUN_AT + 4_000, TaskExecutionState.TaskExecutionStateCompleted));

    expect(toastSuccess).toHaveBeenCalledWith("Scan", { description: "sweep east" });
  });

  it("stops waiting for a run whose entity the engine deletes while rewound", async () => {
    const RUN_AT = NOW - 30_000;

    const scan = (fresh: number, state?: TaskExecutionState) =>
      create(EntitySchema, {
        id: "scan-4",
        lifetime: { fresh: timestampFromMs(fresh) },
        taskable: create(TaskableComponentSchema, { label: "Scan" }),
        ...(state !== undefined && {
          taskExecution: create(TaskExecutionComponentSchema, { state, reason: "sweep east" }),
        }),
      });

    recordAt(NOW - 45 * MIN, scan(NOW - 45 * MIN));
    await connect(scan(RUN_AT - MIN));
    toastOutcome("scan-4", { label: "Scan", since: timestampFromMs(RUN_AT - MIN) });
    await live(scan(RUN_AT, TaskExecutionState.TaskExecutionStatePending));

    await seekAndShow(NOW - 30 * MIN);
    await live(scan(RUN_AT), Expired);
    await live(scan(RUN_AT + 4_000, TaskExecutionState.TaskExecutionStateCompleted));

    expect(toastSuccess).not.toHaveBeenCalled();
  });
});

describe("seek replies", () => {
  it("drops a reply that arrives after going live", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    recordAt(NOW - 20 * MIN, track("k-12", NOW - 20 * MIN, 69.77, 19.16));
    await connect(track("live-4", NOW - MIN, 69.5, 18.7));
    const instants: (number | null)[] = [];
    onTestFinished(useEntityStore.subscribe((state) => instants.push(state.historyAt)));

    const first = await seek(NOW - 40 * MIN);
    await goLive();
    useHistoryStore.getState().seek(NOW - 19 * MIN);
    await vi.advanceTimersByTimeAsync(0);
    await first.answer();

    expect(instants, "the instant asked before going live is never shown").not.toContain(
      servedAt(NOW - 40 * MIN),
    );
  });

  it("asks for a new instant after going live at once, and ignores the abandoned reply", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    recordAt(NOW - 20 * MIN, track("k-12", NOW - 20 * MIN, 69.77, 19.16));
    await connect();

    const abandoned = await seek(NOW - 40 * MIN);
    await goLive();
    const current = await seek(NOW - 19 * MIN);

    expect(snapshot, "the new seek does not wait for the abandoned one").toHaveBeenCalledTimes(2);

    await current.answer();
    await abandoned.answer();

    expect(shown().historyAt, "clamped to the end of the recording").toBe(NOW - 20 * MIN);
    expect(shown().entities.get("k-12")?.geo?.latitude).toBe(69.77);
  });

  it("never asks for an instant still waiting when the app went live", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    await connect();

    const abandoned = await seek(NOW - 40 * MIN);
    useHistoryStore.getState().seek(NOW - 35 * MIN);
    await vi.advanceTimersByTimeAsync(0);
    await goLive();
    await abandoned.answer();

    expect(
      snapshot,
      "the waiting instant went with the rewind it was asked in",
    ).toHaveBeenCalledTimes(1);
    expect(shown().historyAt).toBeNull();
  });

  it("keeps the shown instant and reports the error when a seek fails while rewound", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    recordAt(NOW - 20 * MIN, track("k-12", NOW - 20 * MIN, 69.77, 19.16));
    await connect();

    await seekAndShow(NOW - 30 * MIN);
    await (await seek(NOW - 18 * MIN)).fail("deadline exceeded");

    expect(shown().historyAt).toBe(NOW - 30 * MIN);
    expect(shown().entities.get("k-12")?.geo?.latitude).toBe(69.71);
    expect(useHistoryStore.getState().seekError).toEqual({
      at: NOW - 18 * MIN,
      reason: "deadline exceeded",
    });

    await seekAndShow(NOW - 15 * MIN);

    expect(useHistoryStore.getState().seekError).toBeNull();
  });
});

describe("the live world while rewound", () => {
  it("a reconnect empties only the live world", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    await connect(track("a-1", NOW - MIN, 69.5, 18.7), track("b-2", NOW - MIN, 69.52, 18.75));
    await seekAndShow(NOW - 30 * MIN);

    await reconnect();

    expect(shownIds()).toEqual(["k-12"]);
    expect(getLiveEntity("a-1")).toBeUndefined();

    latestStream().start();
    await live(track("a-1", NOW, 69.51, 18.72));

    expect(getLiveEntity("a-1")?.geo?.latitude).toBe(69.51);
    expect(shownIds()).toEqual(["k-12"]);
  });

  it("tells live readers of a reconnect", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    await connect(track("a-1", NOW - MIN, 69.5, 18.7));
    await seekAndShow(NOW - 30 * MIN);

    const beforeReconnect = shown().liveChange;
    await reconnect();

    expect(shown().liveChange, "the reconnect cleared the live world").not.toBe(beforeReconnect);
  });

  it("tells live readers of an entity fetched while rewound", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    await connect(track("a-1", NOW - MIN, 69.5, 18.7));
    await seekAndShow(NOW - 30 * MIN);

    const heard = vi.fn();
    onTestFinished(useEntityStore.subscribe(heard));
    getEntity.mockResolvedValueOnce({ entity: track("t-9", NOW, 69.42, 18.55) });
    await useEntityStore.getState().fetchEntity("t-9");

    expect(heard).toHaveBeenCalled();
    expect(shown().liveChange.updatedIds).toEqual(new Set(["t-9"]));
    expect(shownIds(), "a live track never shows in the past").toEqual(["k-12"]);
  });

  it("keeps the stream's copy of an entity fetched while rewound", async () => {
    recordAt(NOW - 45 * MIN, track("k-12", NOW - 45 * MIN, 69.71, 19.03));
    await connect();
    await seekAndShow(NOW - 30 * MIN);

    let respond: (entity: Entity) => void = () => {};

    getEntity.mockReturnValueOnce(new Promise((done) => (respond = (entity) => done({ entity }))));
    const fetching = useEntityStore.getState().fetchEntity("t-9");
    await live(track("t-9", NOW, 69.44, 18.58, "from the stream"));
    respond(track("t-9", NOW - MIN, 69.4, 18.5, "fetched"));
    await fetching;

    expect(getLiveEntity("t-9")?.label).toBe("from the stream");
  });

  it("going live before a reconnect's snapshot refills reports nothing as left", async () => {
    recordAt(
      NOW - 45 * MIN,
      track("k-12", NOW - 45 * MIN, 69.71, 19.03),
      track("b-2", NOW - 45 * MIN, 69.57, 18.81),
      track("c-3", NOW - 45 * MIN, 69.59, 18.86),
    );
    await connect(
      track("a-1", NOW - MIN, 69.5, 18.7),
      track("b-2", NOW - MIN, 69.52, 18.75),
      track("c-3", NOW - MIN, 69.54, 18.79),
    );
    useSelectionStore.getState().select("c-3");
    await seekAndShow(NOW - 30 * MIN);
    await reconnect();
    latestStream().start();
    await live(track("a-1", NOW, 69.5, 18.7));

    await goLive();

    expect(shown().lastChange.leftIds, "a world still refilling has not left").toEqual(new Set());
    expect(shown().lastChange.deletedIds).toEqual(new Set());
    expect(useSelectionStore.getState().selectedEntityId).toBe("c-3");

    await live(track("b-2", NOW, 69.52, 18.75));
    await live(track("c-3", NOW, 69.54, 18.79));

    expect(shownIds()).toEqual(["a-1", "b-2", "c-3"]);
  });
});
