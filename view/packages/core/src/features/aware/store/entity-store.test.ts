import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import type { Entity, ListEntitiesRequest } from "@projectqai/proto/world";
import {
  ClassificationComponentSchema,
  ClassificationIdentity,
  ControllerSchema,
  DetectionComponentSchema,
  EntityChange,
  EntitySchema,
  GeoSpatialComponentSchema,
  LifetimeSchema,
  Priority,
  SymbolComponentSchema,
  TaskableComponentSchema,
  TaskExecutionComponentSchema,
  TaskExecutionState,
  TrackComponentSchema,
} from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

const watchEntitiesMock = vi.fn();
const getLocalNodeMock = vi.fn(() => new Promise(() => {})); // never resolves by default
const getEntityMock = vi.fn();

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: {
    watchEntities: (...args: unknown[]) =>
      watchEntitiesMock(...(args as Parameters<typeof watchEntitiesMock>)),
    getLocalNode: (...args: unknown[]) =>
      getLocalNodeMock(...(args as Parameters<typeof getLocalNodeMock>)),
    getEntity: (...args: unknown[]) => getEntityMock(...(args as Parameters<typeof getEntityMock>)),
  },
}));

const toastSuccessMock = vi.fn();

vi.mock("@hydris/ui/lib/sonner", () => ({
  toast: {
    success: (...args: unknown[]) => toastSuccessMock(...args),
    error: vi.fn(),
    dismiss: vi.fn(),
  },
}));

import { toastOutcome } from "../../../lib/api/task-outcomes";
import { diffHistory } from "../utils/history-frame";
import {
  onEntityDeleted,
  selectIsConnected,
  selectStreamError,
  useEntityStore,
} from "./entity-store";
import {
  selectEditingEntityId,
  selectIsPlacing,
  selectPlacement,
  useMapModeStore,
} from "./map-mode-store";
import { useSelectionStore } from "./selection-store";

const Updated = EntityChange.EntityChangeUpdated;
const Replaced = EntityChange.EntityChangeReplaced;
const Expired = EntityChange.EntityChangeExpired;

type StreamEvent = { entity?: Entity; t: EntityChange };

function makeStream() {
  let pushResolve: ((r: IteratorResult<StreamEvent>) => void) | null = null;
  let pushReject: ((e: Error) => void) | null = null;
  const queue: Array<IteratorResult<StreamEvent> | { error: Error }> = [];

  const iterator = {
    [Symbol.asyncIterator]() {
      return this;
    },
    next(): Promise<IteratorResult<StreamEvent>> {
      const item = queue.shift();
      if (item) {
        if ("error" in item) return Promise.reject(item.error);
        return Promise.resolve(item);
      }
      return new Promise((res, rej) => {
        pushResolve = res;
        pushReject = rej;
      });
    },
  };

  const push = (e: StreamEvent) => {
    if (pushResolve) {
      pushResolve({ value: e, done: false });
      pushResolve = null;
      pushReject = null;
    } else {
      queue.push({ value: e, done: false });
    }
  };

  const fail = (err: Error) => {
    if (pushReject) {
      pushReject(err);
      pushResolve = null;
      pushReject = null;
    } else {
      queue.push({ error: err });
    }
  };

  const end = () => {
    if (pushResolve) {
      pushResolve({ value: undefined, done: true });
      pushResolve = null;
      pushReject = null;
    } else {
      queue.push({ value: undefined, done: true });
    }
  };

  return { iterator, push, fail, end };
}

const EDIT_START = { type: "coordinate", position: { lat: 52.38, lng: 13.51 } } as const;
const EDIT_END = { type: "coordinate", position: { lat: 52.36, lng: 13.54 } } as const;
const EDIT_MOVED = { type: "coordinate", position: { lat: 52.35, lng: 13.56 } } as const;

function startEdit(id: string) {
  useMapModeStore.getState().enter({
    kind: "edit",
    entityId: id,
    shape: { kind: "range", points: [EDIT_START, EDIT_END] },
  });
}

const RUN_REQUESTED_MS = Date.UTC(2026, 10, 9, 9, 11, 41);

function scan(freshMs: number, state?: TaskExecutionState): Entity {
  return entity("scan", {
    lifetime: create(LifetimeSchema, { fresh: timestampFromMs(freshMs) }),
    taskable: create(TaskableComponentSchema, { label: "Scan" }),
    ...(state !== undefined && {
      taskExecution: create(TaskExecutionComponentSchema, { state, reason: "sweep north" }),
    }),
  });
}

function entity(id: string, extra?: Partial<Entity>): Entity {
  return {
    id,
    geo: { latitude: 0, longitude: 0, altitude: 0 },
    symbol: { milStd2525C: "SFGPU------" },
    ...extra,
  } as Entity;
}

function cameraBox(id: string): Entity {
  return entity(id, {
    detection: create(DetectionComponentSchema, {
      detectorEntityId: "cam",
      imageBbox: { x: 10, y: 20, width: 30, height: 40, frameWidth: 640, frameHeight: 360 },
    }),
  });
}

// flush all pending microtasks
async function flushMicrotasks() {
  for (let i = 0; i < 10; i++) {
    await Promise.resolve();
  }
}

beforeEach(() => {
  vi.useFakeTimers();
  watchEntitiesMock.mockReset();
  getLocalNodeMock.mockReset();
  getLocalNodeMock.mockReturnValue(new Promise(() => {}));
  useEntityStore.getState().reset();
  useSelectionStore.getState().clearSelection();
  useMapModeStore.setState(useMapModeStore.getInitialState(), true);
  toastSuccessMock.mockReset();
});

afterEach(() => {
  useEntityStore.getState().reset();
  vi.useRealTimers();
});

describe("batching and flush", () => {
  it("events wait for the next frame and land in one change", async () => {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);

    useEntityStore.getState().startStream();
    await flushMicrotasks();

    push({ entity: entity("e1"), t: Replaced });
    push({ entity: cameraBox("e2"), t: Replaced });
    push({ entity: entity("e3"), t: Replaced });
    await flushMicrotasks();

    expect(useEntityStore.getState().entities.size).toBe(0);

    await vi.advanceTimersByTimeAsync(16);

    expect(useEntityStore.getState().entities.size).toBe(3);
    expect(useEntityStore.getState().lastChange.updatedIds).toEqual(new Set(["e1", "e2", "e3"]));
  });

  it("an immediate priority entity waits for the next frame", async () => {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);

    useEntityStore.getState().startStream();
    await flushMicrotasks();

    push({ entity: entity("urgent", { priority: Priority.PriorityImmediate }), t: Replaced });
    await flushMicrotasks();

    expect(useEntityStore.getState().entities.has("urgent")).toBe(false);

    await vi.advanceTimersByTimeAsync(16);

    expect(useEntityStore.getState().entities.has("urgent")).toBe(true);
  });

  it("deletes remove entities from the store", async () => {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);

    useEntityStore.getState().startStream();
    await flushMicrotasks();

    // seed
    push({ entity: entity("e1"), t: Replaced });
    await vi.advanceTimersByTimeAsync(250);
    expect(useEntityStore.getState().entities.has("e1")).toBe(true);

    // delete
    push({ entity: entity("e1"), t: Expired });
    await vi.advanceTimersByTimeAsync(250);

    expect(useEntityStore.getState().entities.has("e1")).toBe(false);
    expect(useEntityStore.getState().lastChange.deletedIds.has("e1")).toBe(true);
  });

  it("startStream is idempotent — second call does not open a second connection", async () => {
    const { iterator } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);

    useEntityStore.getState().startStream();
    useEntityStore.getState().startStream();
    await flushMicrotasks();

    expect(watchEntitiesMock).toHaveBeenCalledOnce();
  });
});

describe("stop and reconnect", () => {
  it("stopStream reads as not connected and further events cause no store change", async () => {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);

    useEntityStore.getState().startStream();
    await flushMicrotasks();

    // get connected first
    push({ entity: entity("e1"), t: Replaced });
    await vi.advanceTimersByTimeAsync(250);
    expect(useEntityStore.getState().entities.size).toBe(1);

    useEntityStore.getState().stopStream();
    await flushMicrotasks();

    expect(selectIsConnected(useEntityStore.getState())).toBe(false);
    expect(selectStreamError(useEntityStore.getState()), "stopping is not a failure").toBeNull();

    // push after stop — should not change entities
    push({ entity: entity("e2"), t: Replaced });
    await vi.advanceTimersByTimeAsync(250);

    expect(useEntityStore.getState().entities.has("e2")).toBe(false);
  });

  it("backoff doubles on repeated failure — second reconnect fires after ~500ms", async () => {
    let callCount = 0;
    const streams = [makeStream(), makeStream(), makeStream()];
    watchEntitiesMock.mockImplementation(() => {
      const s = streams[callCount] ?? makeStream();
      callCount++;
      return s.iterator;
    });

    useEntityStore.getState().startStream();
    await flushMicrotasks();

    // establish, then fail stream 0
    streams[0]!.push({ entity: entity("e1"), t: Replaced });
    await flushMicrotasks();
    streams[0]!.fail(new Error("fail1"));
    await flushMicrotasks();

    // first reconnect at 250ms
    await vi.advanceTimersByTimeAsync(250);
    await flushMicrotasks();
    expect(watchEntitiesMock).toHaveBeenCalledTimes(2);

    streams[1]!.fail(new Error("fail2"));
    await flushMicrotasks();

    // second reconnect should be at 500ms, not 250ms
    await vi.advanceTimersByTimeAsync(499);
    await flushMicrotasks();
    expect(watchEntitiesMock).toHaveBeenCalledTimes(2); // not yet

    await vi.advanceTimersByTimeAsync(1);
    await flushMicrotasks();
    expect(watchEntitiesMock).toHaveBeenCalledTimes(3);
  });

  it("stop then immediate restart yields exactly one live stream, and the dead session does not reconnect", async () => {
    const stream1 = makeStream();
    const stream2 = makeStream();
    let callCount = 0;
    watchEntitiesMock.mockImplementation(() => {
      callCount++;
      return callCount === 1 ? stream1.iterator : stream2.iterator;
    });

    useEntityStore.getState().startStream();
    await flushMicrotasks();

    stream1.push({ entity: entity("e1"), t: Replaced });
    await vi.advanceTimersByTimeAsync(250);

    useEntityStore.getState().stopStream();
    // the old stream rejects after stop, as an abort delivered asynchronously does
    stream1.fail(new Error("aborted"));
    // a new session starts before the rejection is processed
    useEntityStore.getState().startStream();
    await flushMicrotasks();

    await vi.advanceTimersByTimeAsync(10_000);
    await flushMicrotasks();

    // one call per session, no third from the dead session's reconnect
    expect(watchEntitiesMock).toHaveBeenCalledTimes(2);
  });
});

async function showRecorded(recorded: Entity[], at: number) {
  const { entities, applyHistory } = useEntityStore.getState();
  applyHistory(diffHistory(entities, recorded, at));
  await vi.advanceTimersByTimeAsync(16);
}

describe("history mode", () => {
  it("shows a recorded instant while live events keep applying, and resumes live", async () => {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);

    useEntityStore.getState().startStream();
    await flushMicrotasks();
    push({ entity: entity("live1"), t: Replaced });
    await flushMicrotasks();
    await vi.advanceTimersByTimeAsync(250);
    expect(useEntityStore.getState().entities.has("live1")).toBe(true);

    await showRecorded([entity("old1"), entity("old2")], 1000);
    let st = useEntityStore.getState();
    expect(st.historyAt).toBe(1000);
    expect([...st.entities.keys()].sort()).toEqual(["old1", "old2"]);
    const versionInHistory = st.lastChange.version;

    // live traffic during history goes to the live world only
    push({ entity: entity("live2"), t: Replaced });
    push({ entity: entity("live1"), t: Expired });
    await flushMicrotasks();
    await vi.advanceTimersByTimeAsync(250);
    st = useEntityStore.getState();
    expect([...st.entities.keys()].sort()).toEqual(["old1", "old2"]);
    expect(st.lastChange.version).toBe(versionInHistory);

    // optimistic edits are ignored while scrubbing
    useEntityStore.getState().updateEntity("old1", { label: "edited" });
    expect(useEntityStore.getState().entities.get("old1")?.label).toBeUndefined();

    useEntityStore.getState().resumeLive();
    st = useEntityStore.getState();
    expect(st.historyAt).toBeNull();
    expect([...st.entities.keys()]).toEqual(["live2"]);
  });

  it("scrubbing to another instant replaces the recorded world, not the live world", async () => {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();
    push({ entity: entity("live1"), t: Replaced });
    await flushMicrotasks();
    await vi.advanceTimersByTimeAsync(250);

    await showRecorded([entity("a")], 1000);
    await showRecorded([entity("b")], 2000);
    expect([...useEntityStore.getState().entities.keys()]).toEqual(["b"]);
    useEntityStore.getState().resumeLive();
    expect([...useEntityStore.getState().entities.keys()]).toEqual(["live1"]);
  });

  it("shows only the newest of two frames handed over within one frame", async () => {
    const { iterator } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();
    const instants: (number | null)[] = [];
    onTestFinished(useEntityStore.subscribe((state) => instants.push(state.historyAt)));

    const { entities, applyHistory } = useEntityStore.getState();
    applyHistory(diffHistory(entities, [entity("a")], 1000));
    applyHistory(diffHistory(entities, [entity("b")], 2000));
    await vi.advanceTimersByTimeAsync(16);

    expect(instants).toEqual([2000]);
    expect([...useEntityStore.getState().entities.keys()]).toEqual(["b"]);
  });
});

describe("fetchEntity in history mode", () => {
  it("adds undrawn evidence to the recorded world and keeps it, never live tracks", async () => {
    const { iterator } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();
    await showRecorded([entity("old")], 1000);

    getEntityMock.mockResolvedValueOnce({ entity: { id: "clip", artifact: {} } as Entity });
    await useEntityStore.getState().fetchEntity("clip");
    expect(useEntityStore.getState().entities.has("clip")).toBe(true);

    getEntityMock.mockResolvedValueOnce({ entity: entity("track") });
    await useEntityStore.getState().fetchEntity("track");
    expect(useEntityStore.getState().entities.has("track")).toBe(false);

    // the next instant keeps the evidence
    await showRecorded([entity("older")], 500);
    expect([...useEntityStore.getState().entities.keys()].sort()).toEqual(["clip", "older"]);

    useEntityStore.getState().resumeLive();
    expect(useEntityStore.getState().entities.has("track")).toBe(true);
  });
});

describe("a silent stream", () => {
  function streamsThatAbort(count: number) {
    const streams = Array.from({ length: count }, () => makeStream());
    let opened = 0;

    watchEntitiesMock.mockImplementation(
      (_request: ListEntitiesRequest, { signal }: { signal: AbortSignal }) => {
        const stream = streams[opened++]!;
        signal.addEventListener("abort", () => stream.fail(new Error("aborted")));

        return stream.iterator;
      },
    );

    return streams;
  }

  it("counts 90 s without any event as a drop and reconnects", async () => {
    const [first] = streamsThatAbort(2);

    useEntityStore.getState().startStream();
    first!.push({ entity: entity("e1"), t: Replaced });
    await vi.advanceTimersByTimeAsync(89_999);

    expect(selectIsConnected(useEntityStore.getState())).toBe(true);
    expect(selectStreamError(useEntityStore.getState())).toBeNull();

    await vi.advanceTimersByTimeAsync(1);

    expect(selectIsConnected(useEntityStore.getState())).toBe(false);
    expect(selectStreamError(useEntityStore.getState())).toBeInstanceOf(Error);

    await vi.advanceTimersByTimeAsync(250);

    expect(watchEntitiesMock).toHaveBeenCalledTimes(2);
  });

  it.each([
    ["an entity update", { entity: entity("e2"), t: Replaced }],
    ["a heartbeat", { t: EntityChange.EntityChangeHeartbeat }],
  ])("%s at 89 s restarts the 90 s wait", async (_, event) => {
    const [first] = streamsThatAbort(2);

    useEntityStore.getState().startStream();
    first!.push({ entity: entity("e1"), t: Replaced });
    await vi.advanceTimersByTimeAsync(89_000);
    first!.push(event);
    await vi.advanceTimersByTimeAsync(89_999);

    expect(selectStreamError(useEntityStore.getState())).toBeNull();
    expect(watchEntitiesMock).toHaveBeenCalledTimes(1);

    await vi.advanceTimersByTimeAsync(1);

    expect(selectStreamError(useEntityStore.getState())).toBeInstanceOf(Error);
  });

  it("leaves no timer behind from a stream that dropped", async () => {
    const [first, second] = streamsThatAbort(2);

    useEntityStore.getState().startStream();
    first!.push({ entity: entity("e1"), t: Replaced });
    await vi.advanceTimersByTimeAsync(1_000);
    const timersWithOneStream = vi.getTimerCount();

    first!.fail(new Error("boom"));
    await vi.advanceTimersByTimeAsync(250);
    second!.push({ entity: entity("e1"), t: Replaced });
    await vi.advanceTimersByTimeAsync(1_000);

    expect(watchEntitiesMock).toHaveBeenCalledTimes(2);
    expect(vi.getTimerCount()).toBe(timersWithOneStream);
  });
});

describe("a new stream after a reconnect", () => {
  type Stream = ReturnType<typeof makeStream>;

  function streamsInOrder(count: number): Stream[] {
    const streams = Array.from({ length: count }, makeStream);
    let opened = 0;
    watchEntitiesMock.mockImplementation(() => streams[opened++]!.iterator);

    return streams;
  }

  function snapshot(stream: Stream, ...entities: Entity[]) {
    stream.push({ t: EntityChange.EntityChangeInvalid });

    for (const sent of entities) stream.push({ entity: sent, t: Replaced });
  }

  const named = (id: string, label: string) => entity(id, { label });

  const track = (id: string, label: string) =>
    entity(id, { label, track: create(TrackComponentSchema) });

  const detection = (id: string) =>
    entity(id, { detection: create(DetectionComponentSchema, { detectorEntityId: "sensor1" }) });

  const ids = () => [...useEntityStore.getState().entities.keys()].sort();

  const labelOf = (id: string) => useEntityStore.getState().entities.get(id)?.label;

  async function connect(stream: Stream, ...entities: Entity[]) {
    useEntityStore.getState().startStream();
    await flushMicrotasks();
    snapshot(stream, ...entities);
    await vi.advanceTimersByTimeAsync(250);
  }

  const RECONNECTS = {
    "a stream error": async (current: Stream) => {
      current.fail(new Error("lost"));
      await flushMicrotasks();
      await vi.advanceTimersByTimeAsync(250);
    },
    "a stream the engine ends": async (current: Stream) => {
      current.end();
      await flushMicrotasks();
      await vi.advanceTimersByTimeAsync(250);
    },
    "a stop and start": async () => {
      useEntityStore.getState().stopStream();
      useEntityStore.getState().startStream();
      await flushMicrotasks();
    },
  };

  const reconnects = Object.entries(RECONNECTS);

  it.each(reconnects)("starts from the snapshot of %s alone", async (_, reconnect) => {
    const [first, second] = streamsInOrder(2);
    await connect(first!, named("a", "Alpha"), named("b", "Bravo"), named("c", "Charlie"));

    await reconnect(first!);

    expect(ids()).toEqual([]);
    expect(useEntityStore.getState().lastChange.fullClear).toBe(true);

    snapshot(second!, named("a", "Alpha"), named("c", "Charlie 2"));
    await vi.advanceTimersByTimeAsync(250);

    expect(ids()).toEqual(["a", "c"]);
    expect(labelOf("c")).toBe("Charlie 2");
  });

  it.each(reconnects)("keeps the selection across %s", async (_, reconnect) => {
    const [first, second] = streamsInOrder(2);
    await connect(first!, named("a", "Alpha"), named("b", "Bravo"));
    useSelectionStore.getState().select("b");

    await reconnect(first!);
    snapshot(second!, named("a", "Alpha"), named("b", "Bravo 2"));
    await vi.advanceTimersByTimeAsync(250);

    expect(useSelectionStore.getState().selectedEntityId).toBe("b");
    expect(labelOf("b")).toBe("Bravo 2");
  });

  it("keeps an open edit across a stop and start", async () => {
    const [first, second] = streamsInOrder(2);
    await connect(first!, named("a", "Alpha"), named("rb", "R&B"));
    startEdit("rb");
    useMapModeStore.getState().movePoint("rb", 1, EDIT_MOVED);

    await RECONNECTS["a stop and start"]();
    snapshot(second!, named("a", "Alpha"), named("rb", "R&B"));
    await vi.advanceTimersByTimeAsync(250);

    const { mode } = useMapModeStore.getState();
    expect(mode.kind === "edit" && mode.shape.id).toBe("rb");
    expect(mode.kind === "edit" && mode.shape.points).toEqual([EDIT_START, EDIT_MOVED]);
  });

  it("shows a task result that arrives after a stop and start", async () => {
    const [first, second] = streamsInOrder(2);
    await connect(first!, named("a", "Alpha"), scan(RUN_REQUESTED_MS - 60_000));
    toastOutcome("scan", { label: "Scan", since: timestampFromMs(RUN_REQUESTED_MS - 60_000) });
    first!.push({
      entity: scan(RUN_REQUESTED_MS, TaskExecutionState.TaskExecutionStatePending),
      t: Replaced,
    });
    await vi.advanceTimersByTimeAsync(250);

    await RECONNECTS["a stop and start"]();
    snapshot(
      second!,
      named("a", "Alpha"),
      scan(RUN_REQUESTED_MS, TaskExecutionState.TaskExecutionStateRunning),
    );
    await vi.advanceTimersByTimeAsync(250);
    second!.push({
      entity: scan(RUN_REQUESTED_MS + 5_000, TaskExecutionState.TaskExecutionStateCompleted),
      t: Replaced,
    });
    await vi.advanceTimersByTimeAsync(250);

    expect(toastSuccessMock).toHaveBeenCalledWith("Scan", { description: "sweep north" });
  });

  it.each(reconnects)(
    "reports no delete for an entity that returns after %s",
    async (_, reconnect) => {
      const [first, second] = streamsInOrder(2);
      await connect(first!, named("a", "Alpha"), named("rb", "R&B"));
      const deleted = vi.fn();
      onTestFinished(onEntityDeleted("rb", deleted));

      await reconnect(first!);
      snapshot(second!, named("a", "Alpha"), named("rb", "R&B"));
      await vi.advanceTimersByTimeAsync(250);

      expect(deleted).not.toHaveBeenCalled();
    },
  );

  it("leaves no ghosts when a reconnect fails halfway through its snapshot", async () => {
    const [first, second, third] = streamsInOrder(3);
    await connect(first!, named("a", "Alpha"), named("b", "Bravo"), named("c", "Charlie"));

    await RECONNECTS["a stream error"](first!);
    snapshot(second!, named("b", "Bravo 2"), named("e", "Echo"));
    await vi.advanceTimersByTimeAsync(250);

    expect(ids()).toEqual(["b", "e"]);

    await RECONNECTS["a stream error"](second!);
    snapshot(third!, named("a", "Alpha 3"), named("d", "Delta"));
    await vi.advanceTimersByTimeAsync(250);

    const labels = [...useEntityStore.getState().entities].map(([id, kept]) => [id, kept.label]);

    expect(labels.sort()).toEqual([
      ["a", "Alpha 3"],
      ["d", "Delta"],
    ]);
  });

  it("drops a detection the engine lost from the lists", async () => {
    const [first, second] = streamsInOrder(2);
    await connect(first!, detection("d1"), track("t1", "Tango"));
    await vi.advanceTimersByTimeAsync(500);

    expect(useEntityStore.getState().detections.map((d) => d.id)).toEqual(["d1"]);

    await RECONNECTS["a stream error"](first!);
    snapshot(second!, track("t1", "Tango"));
    await vi.advanceTimersByTimeAsync(750);

    expect(useEntityStore.getState().detections).toEqual([]);
    expect(useEntityStore.getState().tracks.map((t) => t.id)).toEqual(["t1"]);
  });

  it.each(reconnects)(
    "updates the lists when %s lands before the list update",
    async (_, reconnect) => {
      const [first, second] = streamsInOrder(2);
      await connect(first!, track("t1", "Tango"), track("t2", "Tango 2"));
      await vi.advanceTimersByTimeAsync(500);

      expect(useEntityStore.getState().tracks.map((t) => t.id)).toEqual(["t1", "t2"]);

      first!.push({ entity: track("t1", "Tango"), t: Expired });
      first!.push({ entity: track("t2", "Tango 2"), t: Expired });
      await vi.advanceTimersByTimeAsync(250);
      await reconnect(first!);
      snapshot(second!);
      await vi.advanceTimersByTimeAsync(1000);

      expect(useEntityStore.getState().tracks).toEqual([]);
    },
  );

  it("reset wipes everything with a full clear", async () => {
    const [first] = streamsInOrder(1);
    await connect(first!, track("t1", "Tango"), detection("d1"));
    await vi.advanceTimersByTimeAsync(500);

    useEntityStore.getState().reset();

    const state = useEntityStore.getState();

    expect(state.entities.size).toBe(0);
    expect(state.detectionEntityIds.size).toBe(0);
    expect([state.tracks, state.detections]).toEqual([[], []]);
    expect(state.lastChange.fullClear).toBe(true);
  });
});

describe("selection of a deleted entity", () => {
  async function connectWith(...entities: Entity[]) {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();

    for (const sent of entities) push({ entity: sent, t: Replaced });

    await vi.advanceTimersByTimeAsync(250);

    return push;
  }

  it("clears the selection when the selected entity is deleted", async () => {
    const push = await connectWith(entity("a"), entity("b"));
    useSelectionStore.getState().select("a");

    push({ entity: entity("b"), t: Expired });
    await vi.advanceTimersByTimeAsync(250);

    expect(
      useSelectionStore.getState().selectedEntityId,
      "another entity's delete keeps the selection",
    ).toBe("a");

    push({ entity: entity("a"), t: Expired });
    await vi.advanceTimersByTimeAsync(250);

    expect(useSelectionStore.getState().selectedEntityId).toBeNull();
  });
});

describe("open edit or placement of a deleted entity", () => {
  async function streaming(...entities: Entity[]) {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();

    for (const sent of entities) push({ entity: sent, t: Replaced });

    await vi.advanceTimersByTimeAsync(250);

    return push;
  }

  it("closes the edit when the edited entity is deleted", async () => {
    const push = await streaming(entity("a"), entity("rb"));
    startEdit("rb");

    push({ entity: entity("a"), t: Expired });
    await vi.advanceTimersByTimeAsync(250);

    expect(
      selectEditingEntityId(useMapModeStore.getState()),
      "another entity's delete keeps the edit",
    ).toBe("rb");

    push({ entity: entity("rb"), t: Expired });
    await vi.advanceTimersByTimeAsync(250);

    expect(selectEditingEntityId(useMapModeStore.getState())).toBeNull();
  });

  it("ends the placement when the placed entity is deleted", async () => {
    const tower = entity("tower-3");
    const push = await streaming(entity("shape-7"), tower);
    useMapModeStore.getState().enter({ kind: "placement", entity: tower });

    push({ entity: entity("shape-7"), t: Expired });
    await vi.advanceTimersByTimeAsync(250);

    expect(
      selectPlacement(useMapModeStore.getState())?.entity.id,
      "another entity's delete keeps the placement",
    ).toBe("tower-3");

    push({ entity: tower, t: Expired });
    await vi.advanceTimersByTimeAsync(250);

    expect(selectIsPlacing(useMapModeStore.getState())).toBe(false);
  });
});

describe("task run of a deleted entity", () => {
  it("stops waiting for the result once the run's entity is deleted", async () => {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();
    push({ entity: scan(RUN_REQUESTED_MS - 60_000), t: Replaced });
    await vi.advanceTimersByTimeAsync(250);

    toastOutcome("scan", { label: "Scan", since: timestampFromMs(RUN_REQUESTED_MS - 60_000) });
    push({
      entity: scan(RUN_REQUESTED_MS, TaskExecutionState.TaskExecutionStatePending),
      t: Replaced,
    });
    await vi.advanceTimersByTimeAsync(250);

    push({ entity: scan(RUN_REQUESTED_MS), t: Expired });
    await vi.advanceTimersByTimeAsync(250);
    push({
      entity: scan(RUN_REQUESTED_MS + 5_000, TaskExecutionState.TaskExecutionStateCompleted),
      t: Replaced,
    });
    await vi.advanceTimersByTimeAsync(250);

    expect(toastSuccessMock).not.toHaveBeenCalled();
  });
});

describe("watching an entity for its delete", () => {
  async function connectWith(...entities: Entity[]) {
    const { iterator, push } = makeStream();
    watchEntitiesMock.mockReturnValue(iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();

    for (const sent of entities) push({ entity: sent, t: Replaced });

    await vi.advanceTimersByTimeAsync(250);

    return push;
  }

  it("reports the delete of the watched entity once", async () => {
    const push = await connectWith(entity("a"), entity("b"), entity("rb"));
    const deleted = vi.fn();
    onTestFinished(onEntityDeleted("rb", deleted));

    push({ entity: entity("b"), t: Expired });
    await vi.advanceTimersByTimeAsync(250);

    expect(deleted, "another entity's delete is not reported").not.toHaveBeenCalled();

    push({ entity: entity("rb"), t: Expired });
    await vi.advanceTimersByTimeAsync(1_000);
    push({ entity: entity("a", { label: "Alpha 2" }), t: Replaced });
    await vi.advanceTimersByTimeAsync(1_000);

    expect(deleted).toHaveBeenCalledTimes(1);
  });
});

describe("fetchEntity", () => {
  function deferredEntity() {
    let resolve: (entity: Entity) => void = () => {};

    const response = new Promise<{ entity: Entity }>((done) => {
      resolve = (fetched) => done({ entity: fetched });
    });

    getEntityMock.mockReturnValueOnce(response);

    return resolve;
  }

  async function startWith(...entities: Entity[]) {
    const stream = makeStream();
    watchEntitiesMock.mockReturnValue(stream.iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();

    for (const seeded of entities) stream.push({ entity: seeded, t: Replaced });

    await vi.advanceTimersByTimeAsync(250);

    return stream;
  }

  it("fills in an entity the stream has not sent", async () => {
    await startWith(entity("t1"));
    const respond = deferredEntity();

    const fetching = useEntityStore.getState().fetchEntity("cfg7");
    respond(entity("cfg7", { label: "Relay" }));

    expect((await fetching)?.label).toBe("Relay");
    expect(useEntityStore.getState().entities.get("cfg7")?.label).toBe("Relay");
  });

  it("does not bring back an entity the stream deleted during the fetch", async () => {
    const stream = await startWith(entity("t1"), entity("t2", { label: "Kilo" }));
    const respond = deferredEntity();

    const fetching = useEntityStore.getState().fetchEntity("t2");
    stream.push({ entity: entity("t2"), t: Expired });
    await vi.advanceTimersByTimeAsync(250);
    respond(entity("t2", { label: "Kilo" }));

    expect(await fetching).toBeNull();
    expect(useEntityStore.getState().entities.has("t2")).toBe(false);
  });

  it("keeps the copy the stream sent during the fetch", async () => {
    const stream = await startWith(entity("t1"));
    const respond = deferredEntity();

    const fetching = useEntityStore.getState().fetchEntity("t9");
    stream.push({ entity: entity("t9", { label: "Lima 2" }), t: Replaced });
    await vi.advanceTimersByTimeAsync(250);
    respond(entity("t9", { label: "Lima 1" }));

    expect((await fetching)?.label).toBe("Lima 2");
    expect(useEntityStore.getState().entities.get("t9")?.label).toBe("Lima 2");
  });
});

describe("a stream of diffs", () => {
  const lifetime = create(LifetimeSchema, { from: timestampFromMs(RUN_REQUESTED_MS) });
  const controller = create(ControllerSchema, { id: "radar.north" });

  const vessel = (classified: boolean) =>
    create(EntitySchema, {
      id: "v7",
      label: classified ? "Vessel 7" : "Vessel 7 lost contact",
      lifetime,
      controller,
      geo: create(GeoSpatialComponentSchema, { latitude: 69.68, longitude: 18.94 }),
      symbol: create(SymbolComponentSchema, { milStd2525C: "SHSPCLFF----" }),
      ...(classified && {
        classification: create(ClassificationComponentSchema, {
          identity: ClassificationIdentity.ClassificationIdentityHostile,
        }),
      }),
    });

  const moved = create(GeoSpatialComponentSchema, { latitude: 69.71, longitude: 19.02 });

  // the engine sends id, lifetime and controller with every diff
  const movedOnly = create(EntitySchema, { id: "v7", lifetime, controller, geo: moved });

  const shown = () => useEntityStore.getState().entities.get("v7");

  async function connect() {
    const stream = makeStream();
    watchEntitiesMock.mockReturnValue(stream.iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();

    return stream;
  }

  it("asks for diffs and keeps the components a diff leaves out", async () => {
    const stream = await connect();
    stream.push({ entity: vessel(true), t: Replaced });
    await vi.advanceTimersByTimeAsync(16);
    stream.push({ entity: movedOnly, t: Updated });
    await vi.advanceTimersByTimeAsync(16);

    expect(watchEntitiesMock.mock.calls[0]![0].behaviour.diff).toBe(true);
    expect(shown()).toEqual({ ...vessel(true), geo: moved });
  });

  it("drops a classification the replacing entity lacks, also under a later diff", async () => {
    const stream = await connect();
    stream.push({ entity: vessel(true), t: Replaced });
    await vi.advanceTimersByTimeAsync(16);
    stream.push({ entity: vessel(false), t: Replaced });
    await vi.advanceTimersByTimeAsync(16);
    stream.push({ entity: movedOnly, t: Updated });
    await vi.advanceTimersByTimeAsync(16);

    expect(shown()?.classification).toBeUndefined();
    expect(shown()).toEqual({ ...vessel(false), geo: moved });
  });

  it("applies a diff to the entity sent earlier in the same frame", async () => {
    const stream = await connect();
    stream.push({ entity: vessel(false), t: Replaced });
    await vi.advanceTimersByTimeAsync(16);
    stream.push({ entity: vessel(true), t: Replaced });
    stream.push({ entity: movedOnly, t: Updated });
    await vi.advanceTimersByTimeAsync(16);

    expect(shown()).toEqual({ ...vessel(true), geo: moved });
  });

  it("applies a diff to the live world while a recorded instant is shown", async () => {
    const stream = await connect();
    stream.push({ entity: vessel(true), t: Replaced });
    await vi.advanceTimersByTimeAsync(16);

    const recorded = create(EntitySchema, {
      id: "v7",
      label: "Vessel 7 recorded",
      geo: create(GeoSpatialComponentSchema, { latitude: 69.59, longitude: 18.81 }),
    });

    await showRecorded([recorded], 1000);

    stream.push({ entity: movedOnly, t: Updated });
    await vi.advanceTimersByTimeAsync(16);

    expect(shown()).toEqual(recorded);

    useEntityStore.getState().resumeLive();

    expect(shown()).toEqual({ ...vessel(true), geo: moved });
  });

  it("applies a diff after an expiry to the entity sent again, not the expired one", async () => {
    const stream = await connect();
    stream.push({ entity: vessel(true), t: Replaced });
    await vi.advanceTimersByTimeAsync(16);
    stream.push({ entity: movedOnly, t: Updated });
    stream.push({ entity: create(EntitySchema, { id: "v7" }), t: Expired });
    await vi.advanceTimersByTimeAsync(16);

    expect(shown()).toBeUndefined();

    stream.push({ entity: vessel(false), t: Replaced });
    stream.push({ entity: movedOnly, t: Updated });
    await vi.advanceTimersByTimeAsync(16);

    expect(shown()).toEqual({ ...vessel(false), geo: moved });
  });

  async function fetchFirst(fetched: Entity) {
    getEntityMock.mockResolvedValueOnce({ entity: fetched });
    await useEntityStore.getState().fetchEntity(fetched.id);

    expect(shown(), "the fetch put its copy in first").toEqual(fetched);
  }

  // the engine sends its snapshot whole as Replaced
  it("takes the snapshot copy whole over the copy a fetch put in first", async () => {
    const stream = await connect();
    stream.push({ t: EntityChange.EntityChangeInvalid });
    await fetchFirst(vessel(true));

    stream.push({ entity: vessel(false), t: Replaced });
    await vi.advanceTimersByTimeAsync(16);

    expect(shown()).toEqual(vessel(false));
  });

  it("takes a new stream's snapshot copy whole, though the stream before sent diffs of it", async () => {
    const first = makeStream();
    const second = makeStream();
    watchEntitiesMock.mockReturnValueOnce(first.iterator).mockReturnValueOnce(second.iterator);
    useEntityStore.getState().startStream();
    await flushMicrotasks();
    first.push({ entity: vessel(true), t: Replaced });
    first.push({ entity: movedOnly, t: Updated });
    await vi.advanceTimersByTimeAsync(16);

    first.fail(new Error("lost"));
    await vi.advanceTimersByTimeAsync(250);
    second.push({ t: EntityChange.EntityChangeInvalid });
    await fetchFirst({ ...vessel(true), geo: moved });

    second.push({ entity: vessel(false), t: Replaced });
    await vi.advanceTimersByTimeAsync(16);

    expect(watchEntitiesMock).toHaveBeenCalledTimes(2);
    expect(shown()).toEqual(vessel(false));
  });
});
