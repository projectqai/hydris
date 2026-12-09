import { create } from "@bufbuild/protobuf";
import type { PathPoint } from "@hydris/map-engine/types";
import {
  type Entity,
  EntityChangeResponseSchema,
  EntitySchema,
  GeoSpatialComponentSchema,
} from "@projectqai/proto/world";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

vi.mock("expo-crypto", () => ({ getRandomValues: vi.fn() }));

vi.mock("./world-client", () => ({ worldClient: { push: vi.fn() } }));

import { useEntityStore } from "../../features/aware/store/entity-store";
import { useMapModeStore } from "../../features/aware/store/map-mode-store";
import { diffHistory } from "../../features/aware/utils/history-frame";
import { pushPath, updateDrawing, updateLocation } from "./use-entity-mutation";
import { worldClient } from "./world-client";
import { writeDrawing, writeMetrics } from "./write-drawing";

const first = { type: "coordinate", position: { lat: 48, lng: 11 } } as const;
const second = { type: "coordinate", position: { lat: 48.5, lng: 11.4 } } as const;

function rangeEntity() {
  return create(EntitySchema, {
    id: "range-1",
    label: "R&B",
    shape: writeDrawing("range", [first, second]),
    metric: writeMetrics("range", [first, second]),
  });
}

function ringEntity() {
  return create(EntitySchema, {
    id: "ring-set-1",
    label: "R&B Circle",
    shape: writeDrawing("rb-circle", [first, second], 2, 1_000),
    metric: writeMetrics("rb-circle", [first, second], 2, 1_000),
  });
}

function ringCircles(entity: Entity | undefined) {
  const plane = entity?.shape?.geometry?.planar?.plane;

  if (plane?.case !== "collection") throw new Error("Expected a ring collection");

  return plane.value.geometries.flatMap((geometry) =>
    geometry.plane.case === "circle" ? [geometry.plane.value] : [],
  );
}

describe("updateDrawing metrics", () => {
  beforeEach(() => {
    vi.mocked(worldClient.push).mockReset();
    vi.mocked(worldClient.push).mockResolvedValue(
      create(EntityChangeResponseSchema, { accepted: true }),
    );
  });

  it("removes fixed metrics when a range becomes anchored", async () => {
    const entity = rangeEntity();

    const anchor = create(EntitySchema, {
      id: "track-1",
      geo: create(GeoSpatialComponentSchema, { latitude: 49, longitude: 12 }),
    });

    useEntityStore.setState({
      entities: new Map([
        [entity.id, entity],
        [anchor.id, anchor],
      ]),
    });

    const points: PathPoint[] = [
      { type: "entity", entityId: anchor.id, lastKnownPosition: { lat: 49, lng: 12 } },
      second,
    ];

    await updateDrawing(entity, "range", points);

    const request = vi.mocked(worldClient.push).mock.calls[0]![0];
    expect(request.replacements ?? []).toEqual([]);
    expect(request.changes).toHaveLength(2);
    const [shape, expiry] = request.changes ?? [];
    expect(shape?.shape).toBeDefined();
    expect(shape?.lifetime?.from).toBeDefined();
    expect(shape?.lifetime?.until).toBeUndefined();
    expect(expiry?.metric?.metrics).toEqual([]);
    expect(expiry?.lifetime?.until).toEqual(shape?.lifetime?.from);
    expect(expiry?.shape).toBeUndefined();
    expect(expiry?.label).toBeUndefined();
  });

  it("keeps fixed-coordinate edits on the component update path", async () => {
    const entity = rangeEntity();
    useEntityStore.setState({ entities: new Map([[entity.id, entity]]) });

    await updateDrawing(entity, "range", [first, second]);

    const request = vi.mocked(worldClient.push).mock.calls[0]![0];
    expect(request.changes).toHaveLength(1);
    const [change] = request.changes ?? [];
    expect(change?.metric?.metrics).toHaveLength(2);
    expect(request.replacements ?? []).toEqual([]);
  });
});

describe("updateDrawing ring count", () => {
  beforeEach(() => {
    vi.mocked(worldClient.push).mockReset();
    vi.mocked(worldClient.push).mockResolvedValue(
      create(EntityChangeResponseSchema, { accepted: true }),
    );
    useMapModeStore.setState(useMapModeStore.getInitialState(), true);
  });

  function editToFourRings(entityId: string) {
    useMapModeStore.getState().enter({
      kind: "edit",
      entityId,
      shape: { kind: "rb-circle", points: [first, second], rings: 2, radiusM: 1_000 },
    });
    useMapModeStore.getState().setRings(4);
    const finished = useMapModeStore.getState().finish();

    if (finished?.kind !== "edit") throw new Error("Expected a finished edit");

    return finished.edit;
  }

  it("stores each ring at a whole base-radius multiple around one centre", async () => {
    const entity = ringEntity();
    useEntityStore.setState({ entities: new Map([[entity.id, entity]]) });
    const finished = editToFourRings(entity.id);

    await updateDrawing(entity, finished.kind, finished.points, finished.rings, finished.radiusM);

    const circles = ringCircles(useEntityStore.getState().entities.get(entity.id));
    expect(circles.map((circle) => circle.radiusM)).toEqual([1_000, 2_000, 3_000, 4_000]);
    expect(
      circles.map((circle) => ({
        latitude: circle.center?.latitude,
        longitude: circle.center?.longitude,
      })),
    ).toEqual(Array.from({ length: 4 }, () => ({ latitude: 48, longitude: 11 })));
  });

  it("restores the saved ring set when the update is rejected", async () => {
    const entity = ringEntity();
    useEntityStore.setState({ entities: new Map([[entity.id, entity]]) });
    const finished = editToFourRings(entity.id);
    vi.mocked(worldClient.push).mockResolvedValue(
      create(EntityChangeResponseSchema, { accepted: false, debug: "rejected" }),
    );

    const update = updateDrawing(
      entity,
      finished.kind,
      finished.points,
      finished.rings,
      finished.radiusM,
    );

    expect(ringCircles(useEntityStore.getState().entities.get(entity.id))).toHaveLength(4);

    await expect(update).rejects.toThrow("rejected");
    expect(
      ringCircles(useEntityStore.getState().entities.get(entity.id)).map(
        (circle) => circle.radiusM,
      ),
    ).toEqual([1_000, 2_000]);
  });
});

const origin = { type: "coordinate", position: { lat: 69.65, lng: 18.96 } } as const;
const savedEnd = { type: "coordinate", position: { lat: 69.81, lng: 19.37 } } as const;
const firstEdit = { type: "coordinate", position: { lat: 69.77, lng: 19.52 } } as const;
const secondEdit = { type: "coordinate", position: { lat: 69.7, lng: 19.61 } } as const;
const engineEnd = { type: "coordinate", position: { lat: 69.86, lng: 18.71 } } as const;

const SAVED_GEO = { latitude: 69.65, longitude: 18.96, altitude: 412 };
const FIRST_MOVE = { latitude: 69.71, longitude: 19.04 };
const SECOND_MOVE = { latitude: 69.74, longitude: 19.13, altitude: 431 };
const ENGINE_GEO = { latitude: 69.68, longitude: 18.99, altitude: 405 };

function deferredPush() {
  const pending: { resolve: (accepted: boolean) => void; reject: (err: Error) => void }[] = [];
  vi.mocked(worldClient.push).mockImplementation(
    () =>
      new Promise((resolve, reject) => {
        pending.push({
          resolve: (accepted) => resolve(create(EntityChangeResponseSchema, { accepted })),
          reject,
        });
      }),
  );

  return pending;
}

function stored() {
  const entity = useEntityStore.getState().entities.get("range-7");

  if (!entity) throw new Error("Expected range-7 in the store");

  return entity;
}

function metricValues(metric: Entity["metric"]) {
  return metric?.metrics.map(({ val }) => val);
}

function seedRange() {
  const entity = create(EntitySchema, {
    id: "range-7",
    label: "R&B",
    shape: writeDrawing("range", [origin, savedEnd]),
    metric: writeMetrics("range", [origin, savedEnd]),
    geo: create(GeoSpatialComponentSchema, SAVED_GEO),
  });

  useEntityStore.setState({ entities: new Map([[entity.id, entity]]) });

  return entity;
}

function engineSends(updates: Partial<Entity>) {
  useEntityStore.setState({
    entities: new Map([["range-7", create(EntitySchema, { ...stored(), ...updates })]]),
  });
}

describe("updateDrawing rollback", () => {
  beforeEach(() => {
    vi.mocked(worldClient.push).mockReset();
  });

  it("keeps the second save's shape when only the first fails", async () => {
    seedRange();
    const pending = deferredPush();

    const firstSave = updateDrawing(stored(), "range", [origin, firstEdit]);
    const secondSave = updateDrawing(stored(), "range", [origin, secondEdit]);
    pending[0]!.reject(new Error("engine unreachable"));
    await expect(firstSave).rejects.toThrow("engine unreachable");
    pending[1]!.resolve(true);
    await secondSave;

    expect(stored().shape).toEqual(writeDrawing("range", [origin, secondEdit]));
    expect(metricValues(stored().metric)).toEqual(
      metricValues(writeMetrics("range", [origin, secondEdit])),
    );
  });

  it("goes back to the last accepted shape when two saves both fail", async () => {
    seedRange();
    const pending = deferredPush();

    const firstSave = updateDrawing(stored(), "range", [origin, firstEdit]);
    const secondSave = updateDrawing(stored(), "range", [origin, secondEdit]);
    pending[0]!.reject(new Error("engine unreachable"));
    await expect(firstSave).rejects.toThrow("engine unreachable");
    pending[1]!.reject(new Error("engine unreachable"));
    await expect(secondSave).rejects.toThrow("engine unreachable");

    expect(stored().shape).toEqual(writeDrawing("range", [origin, savedEnd]));
    expect(metricValues(stored().metric)).toEqual(
      metricValues(writeMetrics("range", [origin, savedEnd])),
    );
  });

  it("restores the store's shape, not the stale caller entity", async () => {
    const stale = seedRange();
    engineSends({ shape: writeDrawing("range", [origin, engineEnd]) });
    vi.mocked(worldClient.push).mockRejectedValue(new Error("engine unreachable"));

    await expect(updateDrawing(stale, "range", [origin, firstEdit])).rejects.toThrow();

    expect(stored().shape).toEqual(writeDrawing("range", [origin, engineEnd]));
  });
});

describe("updateLocation rollback", () => {
  beforeEach(() => {
    vi.mocked(worldClient.push).mockReset();
  });

  it("keeps the second move's position when only the first fails", async () => {
    seedRange();
    const pending = deferredPush();

    const firstMove = updateLocation(stored(), FIRST_MOVE);
    const secondMove = updateLocation(stored(), SECOND_MOVE);
    pending[0]!.reject(new Error("engine unreachable"));
    await expect(firstMove).rejects.toThrow("engine unreachable");
    pending[1]!.resolve(true);
    await secondMove;

    expect(stored().geo).toMatchObject(SECOND_MOVE);
  });

  it("goes back to the last accepted position when two moves both fail", async () => {
    seedRange();
    const pending = deferredPush();

    const firstMove = updateLocation(stored(), FIRST_MOVE);
    const secondMove = updateLocation(stored(), SECOND_MOVE);
    pending[0]!.reject(new Error("engine unreachable"));
    await expect(firstMove).rejects.toThrow("engine unreachable");
    pending[1]!.reject(new Error("engine unreachable"));
    await expect(secondMove).rejects.toThrow("engine unreachable");

    expect(stored().geo).toMatchObject(SAVED_GEO);
  });

  it("restores the store's position, not the stale caller entity", async () => {
    const stale = seedRange();
    engineSends({ geo: create(GeoSpatialComponentSchema, ENGINE_GEO) });
    vi.mocked(worldClient.push).mockRejectedValue(new Error("engine unreachable"));

    await expect(updateLocation(stale, FIRST_MOVE)).rejects.toThrow();

    expect(stored().geo).toMatchObject(ENGINE_GEO);
  });

  it("pushes the caller's other geo fields with the new position", async () => {
    const stale = seedRange();
    engineSends({ geo: create(GeoSpatialComponentSchema, ENGINE_GEO) });
    vi.mocked(worldClient.push).mockResolvedValue(
      create(EntityChangeResponseSchema, { accepted: true }),
    );

    await updateLocation(stale, FIRST_MOVE);

    const [change] = vi.mocked(worldClient.push).mock.calls[0]![0].changes ?? [];
    expect(change?.geo).toMatchObject({ ...FIRST_MOVE, altitude: SAVED_GEO.altitude });
  });
});

describe("writes while history is shown", () => {
  beforeEach(() => {
    vi.mocked(worldClient.push).mockReset();
    vi.mocked(worldClient.push).mockResolvedValue(
      create(EntityChangeResponseSchema, { accepted: true }),
    );
  });

  it("refuses drawings and position changes until the view is live again", async () => {
    const live = seedRange();

    const recorded = create(EntitySchema, {
      id: "range-7",
      label: "R&B",
      shape: writeDrawing("range", [origin, engineEnd]),
      metric: writeMetrics("range", [origin, engineEnd]),
      geo: create(GeoSpatialComponentSchema, ENGINE_GEO),
    });

    const { entities, applyHistory, resumeLive } = useEntityStore.getState();

    applyHistory(diffHistory(entities, [recorded], Date.UTC(2026, 10, 16, 6, 5)));
    onTestFinished(resumeLive);
    await new Promise((shown) => requestAnimationFrame(shown));

    await expect(updateDrawing(live, "range", [origin, firstEdit])).rejects.toThrow(
      "Go live to edit",
    );
    await expect(updateDrawing(recorded, "range", [origin, firstEdit])).rejects.toThrow(
      "Go live to edit",
    );
    await expect(updateLocation(live, FIRST_MOVE)).rejects.toThrow("Go live to edit");
    await expect(
      pushPath({ id: "drawing-3", kind: "freeform", points: [origin, firstEdit, secondEdit] }),
    ).rejects.toThrow("Go live to edit");

    expect(worldClient.push, "nothing sent while a recorded instant shows").not.toHaveBeenCalled();

    resumeLive();
    await updateDrawing(live, "range", [origin, firstEdit]);

    expect(worldClient.push).toHaveBeenCalledOnce();
    const [change] = vi.mocked(worldClient.push).mock.calls[0]![0].changes ?? [];
    expect(change?.shape).toEqual(writeDrawing("range", [origin, firstEdit]));
  });

  it("rolls back edits refused after the operator rewound", async () => {
    seedRange();
    const pending = deferredPush();

    const save = updateDrawing(stored(), "range", [origin, firstEdit]);
    const move = updateLocation(stored(), FIRST_MOVE);

    const recorded = create(EntitySchema, {
      id: "range-7",
      label: "R&B",
      shape: writeDrawing("range", [origin, engineEnd]),
      geo: create(GeoSpatialComponentSchema, ENGINE_GEO),
    });

    const { entities, applyHistory, resumeLive } = useEntityStore.getState();

    applyHistory(diffHistory(entities, [recorded], Date.UTC(2026, 10, 16, 6, 5)));
    onTestFinished(resumeLive);
    await new Promise((shown) => requestAnimationFrame(shown));

    pending[0]!.reject(new Error("engine unreachable"));
    await expect(save).rejects.toThrow("engine unreachable");
    pending[1]!.resolve(false);
    await expect(move).rejects.toThrow("Server rejected update");
    resumeLive();

    expect(stored().shape).toEqual(writeDrawing("range", [origin, savedEnd]));
    expect(stored().geo).toMatchObject(SAVED_GEO);
  });
});
