import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { EntityData } from "../types";
import { answerClusterRequest, type ClusterRequest } from "./cluster-logic";
import { createClusterWorkerClient } from "./cluster-worker-client";
import { idAt } from "./entity-table";
import { encodeJson } from "./json";
import { type WireDelta, writeWireEntity } from "./map-delta";
import { createMapEngine, type MapEngine } from "./map-engine";
import { NOT_DRAWN } from "./marker-grouping";

type FakeWorker = {
  onmessage: ((event: { data: unknown }) => void) | null;
  onerror: ((event: { message: string }) => void) | null;
  posted: ClusterRequest[];
  sentAt: number[];
  answered: number;
  terminated: boolean;
  postMessage: (request: ClusterRequest) => void;
  terminate: () => void;
  crash: () => void;
  answer: (request: number) => void;
  // answers every request in the order it came, as the real worker does, including any it asks meanwhile
  answerPending: () => void;
};

function createFakeWorker(): FakeWorker {
  const worker: FakeWorker = {
    onmessage: null,
    onerror: null,
    posted: [],
    sentAt: [],
    answered: 0,
    terminated: false,
    postMessage: (request) => {
      worker.posted.push(request);
      worker.sentAt.push(performance.now());
    },
    terminate: () => {
      worker.terminated = true;
    },
    crash: () => worker.onerror?.({ message: "boom" }),
    answer: (request) =>
      worker.onmessage?.({ data: answerClusterRequest(worker.posted[request]!) }),
    answerPending: () => {
      while (worker.answered < worker.posted.length) worker.answer(worker.answered++);
    },
  };

  return worker;
}

let workers: FakeWorker[] = [];

const latest = () => workers[workers.length - 1]!;

const ALL_TRACKS = { blue: true, red: true, neutral: true, unknown: true, unclassified: true };

const MARKER_UI = {
  tracks: ALL_TRACKS,
  shapesVisible: true,
  clusteringEnabled: true,
  unclusteredIds: new Set<string>(),
};

const truck: EntityData = {
  id: "truck",
  position: { lat: 63.41, lng: 10.39 },
  symbol: "SFGPUCA---",
  affiliation: "blue",
};

const boat: EntityData = {
  id: "boat",
  position: { lat: 63.47, lng: 10.27 },
  symbol: "SHSPXM----",
  affiliation: "red",
};

let engine: MapEngine;
let seq = 0;

function startEngine() {
  engine = createMapEngine({
    renderer: { commit: () => true, redraw: () => true, publish: () => {} },
    onDrawn: () => {},
    onDeltaFailed: (failed) => {
      throw new Error(`the map dropped delta ${failed}`);
    },
    createClusterWorker: createClusterWorkerClient,
  });

  engine.setIntegerZoom(11);
}

// the whole world, as a rebuild sends it
const show = (...entities: EntityData[]) =>
  engine.applyDelta(
    encodeJson<WireDelta>({
      geoChanged: true,
      entities: entities.map(writeWireEntity),
      removed: [],
      fullRebuild: true,
    }),
    ++seq,
  );

// the ids drawn as markers, and whether a cluster answer grouped them
function shown() {
  const { side, grouping } = engine.drawn();

  if (grouping.kind === "none") {
    return {
      clustered: false,
      ids: side.entities.flatMap((entity) => (entity ? [entity.id] : [])),
    };
  }

  const ids: string[] = [];

  grouping.answer.membership.forEach((row, slot) => {
    if (row !== NOT_DRAWN) ids.push(idAt(side, slot)!);
  });

  return { clustered: true, version: grouping.answer.version, ids };
}

beforeEach(() => {
  workers = [];
  seq = 0;
  vi.stubGlobal(
    "Worker",
    vi.fn(function () {
      const worker = createFakeWorker();
      workers.push(worker);

      return worker;
    }),
  );
  vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:cluster-worker-test");
  vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
  vi.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  engine.dispose();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("clusters the worker still owes", () => {
  it("hold new data back until clusters computed from it arrive", () => {
    startEngine();
    latest().answerPending();
    show(truck);
    show(truck, boat);

    expect(engine.drawn().side.entities.filter(Boolean), "nothing new is drawn").toEqual([]);

    latest().answerPending();

    expect(shown()).toMatchObject({ clustered: true, ids: ["truck", "boat"] });
  });

  it("hold nothing back while no worker runs", () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "performance"] });
    startEngine();
    latest().crash();
    latest().crash();
    show(truck);

    expect(shown()).toEqual({ clustered: false, ids: ["truck"] });
  });
});

describe("cluster worker crash", () => {
  it("restarts the worker with the latest entities so markers recover", () => {
    startEngine();
    show(truck);
    latest().answerPending();
    show(truck, boat);

    const crashed = latest();
    crashed.crash();

    expect(crashed.terminated).toBe(true);
    expect(latest()).not.toBe(crashed);

    latest().answerPending();

    expect(shown()).toMatchObject({ clustered: true, ids: ["truck", "boat"] });
    expect(console.error).toHaveBeenCalled();
  });

  it("ignores a late error from a worker it already replaced", () => {
    startEngine();
    show(truck);

    const crashed = latest();
    crashed.crash();

    const replacement = latest();
    crashed.crash();

    expect(workers).toHaveLength(2);

    replacement.answerPending();

    expect(shown()).toMatchObject({ clustered: true, ids: ["truck"] });
  });

  it("ignores a reply from a worker it already replaced", () => {
    // 1.2 km apart: one cluster at zoom 11, three markers at zoom 12
    const trucks = [
      truck,
      { ...truck, id: "truck-east", position: { lat: 63.41, lng: 10.414 } },
      { ...truck, id: "truck-north", position: { lat: 63.4208, lng: 10.39 } },
    ];

    startEngine();
    latest().answerPending();
    show(...trucks);

    const crashed = latest();
    crashed.crash();
    latest().answerPending();
    engine.setIntegerZoom(12);

    // the dead worker still answers the zoom 11 request it held, for the same entities
    crashed.answer(crashed.posted.length - 1);
    latest().answerPending();

    const { grouping } = engine.drawn();

    expect(grouping.kind === "clusters" && grouping.answer.rows.length).toBe(0);
  });

  it("resends the latest entities when a delayed restart comes up", () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "performance"] });
    startEngine();
    show(truck);
    latest().crash();
    latest().crash();

    const started = workers.length;
    show(truck, boat);
    vi.advanceTimersByTime(999);

    expect(workers).toHaveLength(started);

    vi.advanceTimersByTime(1);

    expect(workers).toHaveLength(started + 1);
    expect(latest().posted.map((request) => request.lat.length)).toEqual([2]);
  });

  it("draws without clusters between a crash and its delayed restart, so the map does not wait", () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "performance"] });
    startEngine();
    show(truck);
    latest().crash();
    latest().crash();
    show(truck, boat);

    expect(shown()).toEqual({ clustered: false, ids: ["truck", "boat"] });

    vi.advanceTimersByTime(1000);
    latest().answerPending();

    expect(shown()).toMatchObject({ clustered: true, ids: ["truck", "boat"] });
  });

  it("starts no worker for an error that arrives after dispose", () => {
    startEngine();
    engine.dispose();
    latest().crash();

    expect(workers).toHaveLength(1);
  });

  it("drops a pending retry on dispose", () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    startEngine();

    for (let i = 0; i < 10; i++) latest().crash();

    const started = workers.length;
    engine.dispose();
    vi.advanceTimersByTime(60_000);

    expect(workers).toHaveLength(started);
  });
});

describe("cluster worker restart backoff", () => {
  function crashAndTimeRestart() {
    const before = workers.length;
    latest().crash();
    let waited = 0;

    while (workers.length === before && waited < 120_000) {
      vi.advanceTimersByTime(100);
      waited += 100;
    }

    return waited;
  }

  const restartDelays = (count: number) => Array.from({ length: count }, crashAndTimeRestart);

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "performance"] });
    startEngine();
    show(truck);
  });

  it("restarts at once, then doubles the wait from 1 s up to 30 s", () => {
    expect(restartDelays(8)).toEqual([0, 1000, 2000, 4000, 8000, 16_000, 30_000, 30_000]);
  });

  it("keeps backing off when a restarted worker answers once before crashing", () => {
    expect(restartDelays(3)).toEqual([0, 1000, 2000]);

    latest().answerPending();

    expect(crashAndTimeRestart()).toBe(4000);
  });

  it("resets the backoff only after a worker stays up for 60 s", () => {
    expect(restartDelays(4)).toEqual([0, 1000, 2000, 4000]);

    vi.advanceTimersByTime(59_000);

    expect(crashAndTimeRestart()).toBe(8000);

    vi.advanceTimersByTime(60_000);

    expect(restartDelays(2)).toEqual([0, 1000]);
  });
});

describe("cluster worker filter updates", () => {
  it("clusters a map zoomed out below zoom 0", () => {
    const column = [0, 1, 2].map((i) => ({
      ...truck,
      id: `truck.${i}`,
      position: { lat: truck.position!.lat + i * 0.01, lng: truck.position!.lng },
    }));

    startEngine();
    engine.setIntegerZoom(-2);
    show(...column);
    latest().answerPending();

    const { grouping } = engine.drawn();

    expect(grouping.kind).toBe("clusters");
    expect(grouping.kind === "clusters" && grouping.answer.rows.length).toBe(1);
  });

  it("asks again without the red markers when red is filtered out", () => {
    startEngine();
    show(truck, boat);
    latest().answerPending();

    const asked = latest().posted.length;
    engine.setMarkerUi({ ...MARKER_UI, tracks: { ...ALL_TRACKS, red: false } });

    expect(latest().posted).toHaveLength(asked + 1);

    latest().answerPending();

    expect(shown()).toMatchObject({ clustered: true, ids: ["truck"] });
  });

  it("asks again when the integer zoom changes, and not for the same one", () => {
    startEngine();
    show(truck);
    latest().answerPending();

    const asked = latest().posted.length;
    engine.setIntegerZoom(11);

    expect(latest().posted).toHaveLength(asked);

    engine.setIntegerZoom(12);

    expect(
      latest()
        .posted.slice(asked)
        .map((request) => request.zoom),
    ).toEqual([12]);
  });

  it("sends nothing for an equal filter in a new object or reordered unclustered ids", () => {
    startEngine();
    engine.setMarkerUi({ ...MARKER_UI, unclusteredIds: new Set(["boat", "truck"]) });
    show(truck);
    latest().answerPending();

    const asked = latest().posted.length;
    engine.setMarkerUi({
      ...MARKER_UI,
      tracks: { ...ALL_TRACKS },
      unclusteredIds: new Set(["truck", "boat"]),
    });

    expect(latest().posted).toHaveLength(asked);
  });
});

describe("cluster worker under a change every frame", () => {
  const FRAME_MS = 16;
  const WORKER_FRAMES = 3;

  const truckAt = (frame: number): EntityData => ({
    ...truck,
    position: { lat: 63.41 + frame / 1000, lng: 10.39 },
  });

  // answers each request three frames after the worker is free for it
  function slowWorker() {
    let answered = 0;
    let freeAt = 0;

    return () => {
      const worker = latest();

      while (answered < worker.posted.length) {
        const doneAt = Math.max(worker.sentAt[answered]!, freeAt) + WORKER_FRAMES * FRAME_MS;

        if (doneAt > performance.now()) return;

        freeAt = doneAt;
        worker.answer(answered);
        answered++;
      }
    };
  }

  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["performance"] });
  });

  it("shows the last entities once they stop moving", () => {
    const tick = slowWorker();
    startEngine();
    show(truckAt(0));

    for (let frame = 1; frame <= 80; frame++) {
      vi.advanceTimersByTime(FRAME_MS);
      tick();

      if (frame <= 61) show(truckAt(frame));
    }

    const { side } = engine.drawn();

    expect(shown().clustered).toBe(true);
    expect(side.lat[side.names.slotById.get("truck")!]).toBe(truckAt(61).position!.lat);
  });
});
