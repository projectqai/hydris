import { create } from "@bufbuild/protobuf";
import { createMapEngine } from "@hydris/map-engine/engine";
import { encodeJson } from "@hydris/map-engine/engine/json";
import type { MapViewState } from "@hydris/map-engine/engine/map-delta";
import type { EditKind, GeoPosition, PathPoint } from "@hydris/map-engine/types";
import { destinationDegrees } from "@hydris/map-engine/utils/geodesic-circle";
import { finalBearing, geodesicDistance, initialBearing } from "@hydris/map-engine/utils/geodesy";
import { type Entity, EntitySchema } from "@projectqai/proto/world";
import { beforeEach, describe, expect, it, vi } from "vitest";

// writeDrawing resolves a live anchor through the entity store, which opens
// the world client on import.
vi.mock("../../../lib/api/world-client", () => ({ worldClient: {} }));

const toGeoPoint = (position: GeoPosition) => ({
  latitude: position.lat,
  longitude: position.lng,
});

import { shapeToFeatures } from "../../../../../map-engine/src/utils/shape-to-geojson";
import { CONTROLLER_ID } from "../../../lib/api/controller-id";
import { writeDrawing, writeMetrics } from "../../../lib/api/write-drawing";
import { createMapPusher } from "./map-pusher";
import type { ChangeSet } from "./transform-entities";
import {
  chunkDelta,
  createDeltaBuilder,
  readDrawing,
  readPathPoints,
  shapeCentroid,
  transformEntity,
} from "./transform-entities";

function createEntity(id: string, lat = 0, lng = 0): Entity {
  return {
    id,
    geo: { latitude: lat, longitude: lng, altitude: 0 },
    symbol: { milStd2525C: "SFGPU------" },
  } as Entity;
}

function createChangeSet(version: number, updatedIds: string[]): ChangeSet {
  return {
    version,
    updatedIds: new Set(updatedIds),
    deletedIds: new Set(),
    leftIds: new Set(),
    geoChanged: true,
  };
}

describe("transformEntity", () => {
  it("renders a generic circle across the antimeridian as local fill and outline pieces", () => {
    const entity = transformEntity(
      create(EntitySchema, {
        id: "seam-circle",
        shape: {
          geometry: {
            planar: {
              plane: {
                case: "circle",
                value: { center: { latitude: 73.2, longitude: 179.1 }, radiusM: 185_000 },
              },
            },
          },
        },
      }),
    );
    expect(entity?.isDrawn).toBeUndefined();
    expect(entity?.pathPoints).toBeUndefined();
    expect(entity?.shape).toBeDefined();
    if (!entity?.shape) return;
    const features = shapeToFeatures(
      entity.id,
      entity.shape,
      entity.affiliation ?? "unknown",
      entity.isDrawn,
    );
    expect(features.length).toBeGreaterThan(0);
    for (const feature of features) {
      const paths =
        feature.geometry.type === "Polygon"
          ? feature.geometry.coordinates
          : feature.geometry.type === "LineString"
            ? [feature.geometry.coordinates]
            : [];
      for (const path of paths) {
        for (const [index, point] of path.entries()) {
          const [lng = Number.NaN, lat = Number.NaN] = point;
          const previous = path[index - 1];
          if (previous) {
            expect(
              Math.abs(lng - (previous[0] ?? Number.NaN)),
              "generic circle edges stay on their side of the antimeridian",
            ).toBeLessThan(180);
          }
          expect(Math.abs(lng)).toBeGreaterThan(173);
          expect(lat).toBeGreaterThanOrEqual(71.54215177211239 - 1e-9);
          expect(lat).toBeLessThanOrEqual(74.85758013653857 + 1e-9);
        }
      }
    }
    const outlines = features.filter((feature) => feature.geometry.type === "LineString");
    const fills = features.filter((feature) => feature.geometry.type === "Polygon");
    for (const pieces of [outlines, fills]) {
      const sides = new Set(
        pieces.flatMap((feature) => {
          const point =
            feature.geometry.type === "Polygon"
              ? feature.geometry.coordinates[0]?.[0]
              : feature.geometry.type === "LineString"
                ? feature.geometry.coordinates[0]
                : undefined;
          return point ? [Math.sign(point[0] ?? Number.NaN)] : [];
        }),
      );
      expect(sides, "fill and outline both occupy the two seam-adjacent world copies").toEqual(
        new Set([-1, 1]),
      );
    }
    expect(fills.every((feature) => feature.properties.fillOnly)).toBe(true);
    const rim = outlines.flatMap((feature) =>
      feature.geometry.type === "LineString" ? feature.geometry.coordinates : [],
    );
    for (const { lng, lat } of [
      { lng: -177.4429858630896, lat: 74.5515792225874 },
      { lng: 176.15212090698034, lat: 71.79893603341874 },
    ]) {
      expect(rim).toContainEqual([expect.closeTo(lng, 9), expect.closeTo(lat, 9)]);
    }
  });

  // Level flight is a rate of zero, which is falsey. A non-zero fixture alone
  // cannot tell "absent" from "reported as zero".
  it.each([-4, 0])("carries a vertical velocity of %i into map entity data", (up) => {
    const entity = {
      ...createEntity("moving"),
      kinematics: { velocityEnu: { east: 2, north: 3, up } },
    } as Entity;

    expect(transformEntity(entity)?.velocityEnu).toEqual({ up });
  });

  it("reports no vertical velocity when the entity has no kinematics", () => {
    expect(transformEntity(createEntity("still"))?.velocityEnu).toBeUndefined();
  });
});

describe("readPathPoints", () => {
  type PlanarPointLiteral = {
    latitude: number;
    longitude: number;
    altitude?: number;
    entity?: string;
  };

  function createShapeEntity(
    plane: { case: string; value: unknown },
    controllerId: string | null = CONTROLLER_ID,
  ): Entity {
    return {
      id: "range",
      controller: controllerId === null ? undefined : { id: controllerId },
      shape: { geometry: { planar: { plane } } },
    } as Entity;
  }

  function createRange(points: PlanarPointLiteral[], controllerId?: string | null): Entity {
    return createShapeEntity({ case: "line", value: { points } }, controllerId);
  }

  it("reads a line of more than two points as a freeform, not a range", () => {
    const drawn = createRange([
      { latitude: 0, longitude: 0 },
      { latitude: 1, longitude: 0 },
      { latitude: 1, longitude: 1 },
    ]);

    expect(readDrawing(drawn)?.kind).toBe("freeform");
    // a freeform line still carries readouts, so it renders through the path layer
    expect(readPathPoints(drawn)).toHaveLength(3);
  });

  it("reads a two point line as a range and bearing", () => {
    const range = createRange([
      { latitude: 0, longitude: 0 },
      { latitude: 1, longitude: 0 },
    ]);

    expect(readDrawing(range)?.kind).toBe("range");
  });

  it("ignores a line another producer drew", () => {
    const orbit = createRange(
      [
        { latitude: 1, longitude: 2 },
        { latitude: 4, longitude: 5 },
      ],
      "spacetrack",
    );

    expect(readPathPoints(orbit)).toBeUndefined();
  });

  it.each([
    [
      "radius",
      {
        case: "circle",
        value: { center: { latitude: 48, longitude: 11 }, radiusM: -5000 },
      },
    ],
  ])("does not render a drawn shape with an invalid %s", (_field, plane) => {
    expect(transformEntity(createShapeEntity(plane))).toBeNull();
  });

  it.each([
    ["north bound", { latitude: 91 }],
    ["south bound", { latitude: -91 }],
    ["east bound", { longitude: 181 }],
    ["west bound", { longitude: -181 }],
    ["non-finite latitude", { latitude: Number.NaN }],
    ["non-finite longitude", { longitude: Number.NaN }],
    ["non-finite altitude", { altitude: Number.NaN }],
    ["infinite altitude", { altitude: Number.POSITIVE_INFINITY }],
  ])("rejects a point or anchor snapshot outside the %s", (_name, invalid) => {
    for (const entity of [undefined, "target-1"]) {
      const range = createRange([
        { latitude: 51.3, longitude: -2.7 },
        { latitude: 48.9, longitude: 1.4, entity, ...invalid },
      ]);
      expect(transformEntity(range)).toBeNull();
    }
  });

  it("rejects a blank anchor id", () => {
    expect(
      transformEntity(
        createRange([
          { latitude: 51.3, longitude: -2.7 },
          { latitude: 48.9, longitude: 1.4, entity: " " },
        ]),
      ),
    ).toBeNull();
  });

  it("keeps coordinate bounds and zero altitude", () => {
    const range = createRange([
      { latitude: -90, longitude: 180, altitude: 0 },
      { latitude: 90, longitude: -180 },
    ]);
    expect(transformEntity(range)?.pathPoints).toEqual([
      { type: "coordinate", position: { lat: -90, lng: 180, alt: 0 } },
      { type: "coordinate", position: { lat: 90, lng: -180 } },
    ]);
  });

  it("ignores a line too short to measure", () => {
    expect(readPathPoints(createRange([{ latitude: 1, longitude: 2 }]))).toBeUndefined();
  });

  it.each([
    {
      kind: "circle",
      plane: { case: "circle", value: { center: { latitude: 70, longitude: 13 }, radiusM: 4300 } },
    },
    {
      kind: "rectangle",
      plane: {
        case: "polygon",
        value: {
          outer: {
            points: [
              { latitude: 70, longitude: 13 },
              { latitude: 70.70860943684576, longitude: 14.631661090228496 },
              { latitude: 70.50033901604002, longitude: 15.408231162899193 },
              { latitude: 69.79873921666885, longitude: 13.766452527663175 },
              { latitude: 70, longitude: 13 },
            ],
          },
          holes: [],
        },
      },
    },
  ])("retains the published $kind primitive for zoom-dependent outlines", ({ kind, plane }) => {
    const entity = transformEntity(createShapeEntity(plane));
    expect(entity?.pathKind, "published outlines must retain their logical drawing primitive").toBe(
      kind,
    );
    expect(entity?.pathPoints?.[0]).toEqual({ type: "coordinate", position: { lat: 70, lng: 13 } });
    expect(entity?.shape, "shape visibility and centroid data remain available").toBeDefined();
    expect(entity?.position).toBeDefined();
  });

  const toolRectangle = [
    { latitude: 70, longitude: 13 },
    { latitude: 70.70860943684576, longitude: 14.631661090228496 },
    { latitude: 70.50033901604002, longitude: 15.408231162899193 },
    { latitude: 69.79873921666885, longitude: 13.766452527663175 },
    { latitude: 70, longitude: 13 },
  ];

  // The rebuild keeps only the far corner's depth square to the first edge. A
  // far corner turned 20 degrees at the same depth rebuilds the same fourth
  // corner, so only a check on the third corner catches it.
  const turnedFarCorner = (() => {
    const [first, second, third] = toolRectangle;

    if (!first || !second || !third) throw new Error("a rectangle has three placed corners");

    const firstEdgeEnd = finalBearing(first, second);
    const depth = geodesicDistance(second, third);

    const turned = destinationDegrees(
      { lat: second.latitude, lng: second.longitude },
      firstEdgeEnd + 90 + 20,
      depth / Math.cos((20 * Math.PI) / 180),
    );

    return { latitude: turned.lat, longitude: turned.lng };
  })();

  it.each<{ name: string; outer: PlanarPointLiteral[]; holes: PlanarPointLiteral[][] }>([
    {
      name: "an L of six corners",
      outer: [
        { latitude: 52.3712, longitude: 13.5031 },
        { latitude: 52.3895, longitude: 13.5127 },
        { latitude: 52.3871, longitude: 13.5402 },
        { latitude: 52.379, longitude: 13.5388 },
        { latitude: 52.3801, longitude: 13.561 },
        { latitude: 52.3689, longitude: 13.5577 },
        { latitude: 52.3712, longitude: 13.5031 },
      ],
      holes: [],
    },
    {
      name: "four sides that are not square",
      outer: toolRectangle.map((point, index) =>
        index === 3 ? { ...point, longitude: point.longitude + 0.01 } : point,
      ),
      holes: [],
    },
    {
      name: "a far corner off square",
      outer: toolRectangle.map((point, index) => (index === 2 ? turnedFarCorner : point)),
      holes: [],
    },
    {
      name: "a rectangle that carries on past its closing corner",
      outer: [
        ...toolRectangle,
        { latitude: 69.6, longitude: 12.4 },
        { latitude: 70, longitude: 13 },
      ],
      holes: [],
    },
    {
      name: "a rectangle with a hole",
      outer: toolRectangle,
      holes: [
        [
          { latitude: 70.2, longitude: 14 },
          { latitude: 70.3, longitude: 14.4 },
          { latitude: 70.25, longitude: 14.6 },
          { latitude: 70.2, longitude: 14 },
        ],
      ],
    },
  ])("draws $name under our controller as the polygon it is", ({ outer, holes }) => {
    const entity = transformEntity(
      createShapeEntity({
        case: "polygon",
        value: { outer: { points: outer }, holes: holes.map((points) => ({ points })) },
      }),
    );

    expect(entity?.pathKind, "no rectangle rebuilt from the first three corners").toBeUndefined();
    expect(entity?.pathPoints).toBeUndefined();
    expect(entity?.shape?.type === "polygon" && entity.shape.outer).toEqual(
      outer.map((point) => ({ lat: point.latitude, lng: point.longitude })),
    );
  });

  it("keeps a range from also drawing as a plain shape", () => {
    const range = createRange([
      { latitude: 1, longitude: 2 },
      { latitude: 4, longitude: 5 },
    ]);

    expect(transformEntity(range)?.shape).toBeUndefined();
    expect(transformEntity(range)?.pathPoints).toHaveLength(2);
  });
});

const DETECTIONS_HIDDEN: MapViewState = {
  detectionsVisible: false,
  selectedId: null,
  trackedId: null,
};

let deltas = createDeltaBuilder(DETECTIONS_HIDDEN);

function resetDeltas() {
  deltas = createDeltaBuilder(DETECTIONS_HIDDEN);
}

function accumulateChanges(change: ChangeSet) {
  deltas.accumulate(change);
}

function buildDelta(entities: Map<string, Entity>, detectionEntityIds: Set<string>) {
  return deltas.build(entities, detectionEntityIds);
}

describe("building a delta", () => {
  beforeEach(resetDeltas);

  it("lights a sensor's sectors across a detection's width, whether or not it reports elevation", () => {
    type Bearing = { azimuth: number; elevation?: number; azimuthExtentDeg?: number };

    const sighting = (id: string, detector: string, bearing: Bearing) =>
      create(EntitySchema, { id, detection: { detectorEntityId: detector }, bearing });

    const entities = new Map([
      ["cam", createEntity("cam", 51.9, 4.1)],
      ["radar", createEntity("radar", 52.37, 13.52)],
      ["mast", createEntity("mast", 61.13, 10.44)],
      ["wide", sighting("wide", "cam", { azimuth: 100, elevation: -4.5, azimuthExtentDeg: 30 })],
      ["flat", sighting("flat", "radar", { azimuth: 200 })],
      ["overhead", sighting("overhead", "mast", { azimuth: 100, elevation: 50 })],
    ]);

    accumulateChanges(createChangeSet(1, [...entities.keys()]));

    const { entities: drawn } = buildDelta(entities, new Set(["wide", "flat", "overhead"]));

    const sectorsOf = (id: string) => [
      ...(drawn.find((entity) => entity.id === id)?.activeSectors ?? []),
    ];

    expect(sectorsOf("cam").sort()).toEqual(["east", "south-east"]);
    expect(sectorsOf("radar")).toEqual(["south"]);
    expect(sectorsOf("mast")).toEqual(["east"]);
  });

  it("re-sends a detector only when its active sectors change", () => {
    const sighting = (azimuth: number) =>
      create(EntitySchema, {
        id: "det",
        detection: { detectorEntityId: "cam" },
        bearing: { azimuth, elevation: 10 },
      });

    const entities = new Map([
      ["cam", createEntity("cam", 51.9, 4.1)],
      ["det", sighting(10)],
    ]);

    const detections = new Set(["det"]);
    accumulateChanges(createChangeSet(1, ["cam", "det"]));
    const first = buildDelta(entities, detections);

    const sectorsAt = (delta: ReturnType<typeof buildDelta>) =>
      delta.entities.find((entity) => entity.id === "cam")?.activeSectors;

    entities.set("det", sighting(12));
    accumulateChanges(createChangeSet(2, ["det"]));

    expect(buildDelta(entities, detections).entities).toEqual([]);

    entities.set("det", sighting(190));
    accumulateChanges(createChangeSet(3, ["det"]));
    const moved = buildDelta(entities, detections);

    expect(moved.entities.map((entity) => entity.id)).toEqual(["cam"]);
    expect(sectorsAt(moved)).not.toEqual(sectorsAt(first));

    entities.delete("det");
    detections.delete("det");
    accumulateChanges({ ...createChangeSet(4, []), deletedIds: new Set(["det"]) });
    const cleared = buildDelta(entities, detections);

    expect(cleared.entities.map((entity) => entity.id)).toEqual(["cam"]);
    expect(sectorsAt(cleared)).toBeUndefined();
  });

  // Only e2 changed. Marking every entity updated would let a rebuild that just
  // serialises the changed ids look complete.
  it("includes all entities in fullRebuild delta", () => {
    const entities = new Map([
      ["e1", createEntity("e1", 10, 20)],
      ["e2", createEntity("e2", 30, 40)],
      ["e3", createEntity("e3", 50, 60)],
    ]);
    accumulateChanges(createChangeSet(1, ["e2"]));
    const delta = buildDelta(entities, new Set());

    expect(delta.fullRebuild).toBe(true);
    expect(delta.entities.map((entity) => entity.id).sort()).toEqual(["e1", "e2", "e3"]);
    expect(delta.removed).toHaveLength(0);
  });

  it("returns only changed entities for incremental delta", () => {
    const entities1 = new Map([["e1", createEntity("e1")]]);
    accumulateChanges(createChangeSet(1, ["e1"]));
    buildDelta(entities1, new Set());

    const entities2 = new Map([
      ["e1", createEntity("e1")],
      ["e2", createEntity("e2")],
    ]);
    accumulateChanges(createChangeSet(2, ["e2"]));
    const delta = buildDelta(entities2, new Set());

    expect(delta.fullRebuild).toBeUndefined();
    expect(delta.entities).toHaveLength(1);
    expect(delta.entities[0]?.id).toBe("e2");
  });

  it("splits a large delta into chunks", () => {
    const entities = new Map([
      ["e1", createEntity("e1", 51.3, -2.7)],
      ["e2", createEntity("e2", 48.9, 1.4)],
      ["e3", createEntity("e3", 63.2, 7.8)],
    ]);
    accumulateChanges(createChangeSet(1, [...entities.keys()]));
    buildDelta(entities, new Set());
    accumulateChanges(createChangeSet(2, [...entities.keys()]));

    const shown = { detectionsVisible: true, selectedId: "e2", trackedId: null };
    deltas.setView(shown);
    const chunks = [...chunkDelta(buildDelta(entities, new Set()), 2)];

    expect(chunks.map((chunk) => chunk.entities.map((entity) => entity.id))).toEqual([
      ["e1", "e2"],
      ["e3"],
    ]);
    expect(chunks.map((chunk) => chunk.view)).toEqual([undefined, shown]);
  });

  it("handles clear-all then add-new via sequential incremental deltas", () => {
    const entities = new Map([
      ["e1", createEntity("e1", 10, 20)],
      ["e2", createEntity("e2", 30, 40)],
      ["e3", createEntity("e3", 50, 60)],
    ]);
    accumulateChanges(createChangeSet(1, ["e1", "e2", "e3"]));
    buildDelta(entities, new Set());

    accumulateChanges({
      version: 2,
      updatedIds: new Set(),
      deletedIds: new Set(["e1", "e2", "e3"]),
      leftIds: new Set(),
      geoChanged: true,
    });
    const clearDelta = buildDelta(new Map(), new Set());

    expect(clearDelta.fullRebuild).toBeUndefined();
    expect(clearDelta.removed).toHaveLength(3);
    expect(clearDelta.entities).toHaveLength(0);

    accumulateChanges({
      version: 3,
      updatedIds: new Set(["n1"]),
      deletedIds: new Set(),
      leftIds: new Set(),
      geoChanged: true,
    });
    const addDelta = buildDelta(new Map([["n1", createEntity("n1", 1, 2)]]), new Set());

    expect(addDelta.fullRebuild).toBeUndefined();
    expect(addDelta.entities).toHaveLength(1);
    expect(addDelta.entities[0]?.id).toBe("n1");
    expect(addDelta.removed).toHaveLength(0);
  });
});

describe("redraw skip", () => {
  beforeEach(resetDeltas);

  const PIN_GEO = { latitude: 70.05, longitude: 24.38, altitude: 0 };

  const ray = (id: string, azimuth: number, geo?: typeof PIN_GEO) =>
    create(EntitySchema, {
      id,
      geo,
      detection: { detectorEntityId: "rf1" },
      bearing: { azimuth, elevation: 7 },
      shape: {
        geometry: {
          planar: {
            plane: {
              case: "line" as const,
              value: {
                points: [
                  { latitude: 70.31, longitude: 23.77 },
                  { latitude: 70.31 + azimuth / 300, longitude: 24.05 },
                ],
              },
            },
          },
        },
      },
    });

  const pin = (id: string, azimuth: number) =>
    create(EntitySchema, {
      id,
      geo: PIN_GEO,
      symbol: { milStd2525C: "SUGP------" },
      detection: { detectorEntityId: "rf1" },
      bearing: { azimuth, elevation: 7 },
    });

  const track = (id: string, label: string) =>
    create(EntitySchema, {
      id,
      label,
      geo: { latitude: 69.87, longitude: 25.42, altitude: 120 },
      symbol: { milStd2525C: "SHAPMF----" },
      track: {},
    });

  const assemblyRoot = (outlineId: string) =>
    create(EntitySchema, {
      id: "root1",
      geo: { latitude: 69.94, longitude: 25.07, altitude: 0 },
      symbol: { milStd2525C: "SFGPU-----" },
      assembly: { outline: [outlineId] },
    });

  const rangeAnchoredTo = (anchorId: string) =>
    create(EntitySchema, {
      id: "rb1",
      controller: { id: "operator" },
      shape: {
        geometry: {
          planar: {
            plane: {
              case: "line" as const,
              value: {
                points: [
                  { latitude: 70.42, longitude: 23.58 },
                  { latitude: 70.36, longitude: 23.91, entity: anchorId },
                ],
              },
            },
          },
        },
      },
    });

  const cameraCovering = (coverageId: string) =>
    create(EntitySchema, {
      id: "cam1",
      geo: { latitude: 70.18, longitude: 24.93, altitude: 0 },
      symbol: { milStd2525C: "SFGPUSR---" },
      sensor: { coverage: [coverageId] },
    });

  function nextDelta(
    before: Entity[],
    updates: Entity[],
    view: MapViewState,
    {
      removed = [],
      moved = false,
      fullClear = false,
    }: { removed?: string[]; moved?: boolean; fullClear?: boolean },
  ) {
    const store = new Map(before.map((entity) => [entity.id, entity]));

    const detections = () =>
      new Set([...store.values()].flatMap((entity) => (entity.detection ? [entity.id] : [])));

    deltas.setView(view);
    accumulateChanges(createChangeSet(1, [...store.keys()]));
    const first = buildDelta(store, detections());

    for (const entity of updates) store.set(entity.id, entity);

    for (const id of removed) store.delete(id);

    accumulateChanges({
      version: 2,
      updatedIds: new Set(updates.map((entity) => entity.id)),
      deletedIds: new Set(removed),
      leftIds: new Set(),
      // the store flags geo for deletions and moved positions
      geoChanged: moved || removed.length > 0,
      fullClear,
    });

    return { first, delta: buildDelta(store, detections()) };
  }

  it.each([
    {
      name: "ray update with detections shown",
      before: [ray("r1", 31)],
      updates: [ray("r1", 47)],
      detectionsVisible: true,
      map: "redraws",
    },
    {
      name: "selected ray update",
      before: [ray("r1", 31)],
      updates: [ray("r1", 47)],
      selectedId: "r1",
      map: "redraws",
    },
    { name: "new ray", before: [track("t1", "Alpha")], updates: [ray("r2", 47)], map: "skips" },
    {
      name: "track becoming a ray",
      before: [track("r1", "Alpha")],
      updates: [ray("r1", 47)],
      map: "redraws",
    },
    {
      name: "ray losing its shape",
      before: [ray("r1", 31, PIN_GEO)],
      updates: [pin("r1", 47)],
      map: "redraws",
    },
    {
      name: "detection without a shape",
      before: [pin("p1", 31)],
      updates: [pin("p1", 47)],
      map: "redraws",
    },
    {
      name: "ray and track in one delta",
      before: [ray("r1", 31), track("t1", "Alpha")],
      updates: [ray("r1", 47), track("t1", "Bravo")],
      map: "redraws",
    },
    {
      name: "hidden ray moving its position",
      before: [ray("r1", 31, PIN_GEO)],
      updates: [ray("r1", 31, { latitude: 70.12, longitude: 24.61, altitude: 0 })],
      moved: true,
      map: "not sent",
    },
    {
      name: "hidden ray removed",
      before: [ray("r1", 31), track("t1", "Alpha")],
      updates: [],
      removed: ["r1"],
      map: "redraws",
    },
    {
      name: "hidden ray drawn as an assembly outline",
      before: [assemblyRoot("r1"), ray("r1", 31), ray("r2", 12)],
      updates: [ray("r1", 47)],
      map: "redraws",
    },
    {
      name: "hidden ray next to an outline",
      before: [assemblyRoot("r1"), ray("r1", 31), ray("r2", 12)],
      updates: [ray("r2", 58)],
      map: "not sent",
    },
    {
      name: "hidden ray anchoring a path",
      before: [rangeAnchoredTo("r1"), ray("r1", 31), ray("r2", 12)],
      updates: [ray("r1", 47)],
      map: "redraws",
    },
    {
      name: "hidden ray next to a path anchor",
      before: [rangeAnchoredTo("r1"), ray("r1", 31), ray("r2", 12)],
      updates: [ray("r2", 58)],
      map: "not sent",
    },
    {
      name: "hidden ray drawn as coverage",
      before: [cameraCovering("r1"), ray("r1", 31), ray("r2", 12)],
      updates: [ray("r1", 47)],
      map: "redraws",
    },
    {
      name: "hidden ray next to coverage",
      before: [cameraCovering("r1"), ray("r1", 31), ray("r2", 12)],
      updates: [ray("r2", 58)],
      map: "not sent",
    },
    {
      name: "full rebuild of hidden rays",
      before: [ray("r1", 31)],
      updates: [ray("r1", 47)],
      fullClear: true,
      map: "redraws",
    },
  ])(
    "$name: $map",
    ({ before, updates, detectionsVisible = false, selectedId = null, map, ...rest }) => {
      const view = { detectionsVisible, selectedId, trackedId: null };
      const { first, delta } = nextDelta(before, updates, view, rest);
      const builds = [first, delta];
      let outcome = "not sent";

      // a skipped redraw acks at once, a redraw acks only when deck draws the frame
      const engine = createMapEngine({
        renderer: {
          commit: () => true,
          redraw: () => true,
          publish: () => {
            outcome = "redraws";
          },
        },
        onDrawn: (seq) => {
          if (outcome === "not sent") outcome = "skips";

          pusher.drawn(seq);
        },
        onDeltaFailed: (seq) => {
          throw new Error(`the map dropped delta ${seq}`);
        },
        createClusterWorker: () => ({ post: () => {}, dispose: () => {} }),
      });

      // no clusters from street zoom on, so every delta commits without a worker
      engine.setIntegerZoom(16);

      const pusher = createMapPusher({
        send: (sent, seq) => engine.applyDelta(encodeJson(sent), seq),
        build: () => [builds.shift()!][Symbol.iterator](),
      });

      pusher.changed();
      engine.onAfterRender();
      outcome = "not sent";
      pusher.changed();
      pusher.stop();
      engine.dispose();

      expect(outcome).toBe(map);
    },
  );
});

describe("expiry is engine-driven, not local-clock", () => {
  beforeEach(resetDeltas);

  function expiredEntity(id: string): Entity {
    return {
      id,
      geo: { latitude: 0, longitude: 0, altitude: 0 },
      symbol: { milStd2525C: "SFGPU------" },
      lifetime: { until: { seconds: BigInt(1), nanos: 0 } },
    } as Entity;
  }

  it("keeps an entity whose lifetime.until is already past", () => {
    const entities = new Map([["e1", expiredEntity("e1")]]);
    accumulateChanges(createChangeSet(1, ["e1"]));
    const delta = buildDelta(entities, new Set());

    expect(delta.entities).toHaveLength(1);
    expect(delta.entities[0]?.id).toBe("e1");
    expect(delta.removed).toHaveLength(0);
  });
});

describe("accumulating changes", () => {
  beforeEach(resetDeltas);

  it("merges multiple changes (union of IDs)", () => {
    const entities = new Map([["e1", createEntity("e1")]]);
    accumulateChanges(createChangeSet(1, ["e1"]));
    buildDelta(entities, new Set());

    accumulateChanges(createChangeSet(2, ["e2"]));
    accumulateChanges(createChangeSet(3, ["e3"]));

    const entities2 = new Map([
      ["e1", createEntity("e1")],
      ["e2", createEntity("e2")],
      ["e3", createEntity("e3")],
    ]);
    const delta = buildDelta(entities2, new Set());
    expect(delta.entities).toHaveLength(2);
    const ids = delta.entities.map((e) => e.id).sort();
    expect(ids).toEqual(["e2", "e3"]);
  });

  it("delete overwrites update for same ID", () => {
    const entities = new Map([["e1", createEntity("e1")]]);
    accumulateChanges(createChangeSet(1, ["e1"]));
    buildDelta(entities, new Set());

    accumulateChanges(createChangeSet(2, ["e2"]));
    accumulateChanges({
      version: 3,
      updatedIds: new Set(),
      deletedIds: new Set(["e2"]),
      leftIds: new Set(),
      geoChanged: false,
    });

    const delta = buildDelta(new Map([["e1", createEntity("e1")]]), new Set());
    expect(delta.entities).toHaveLength(0);
    expect(delta.removed).toContain("e2");
  });

  it("update overwrites delete for same ID", () => {
    const entities = new Map([["e1", createEntity("e1")]]);
    accumulateChanges(createChangeSet(1, ["e1"]));
    buildDelta(entities, new Set());

    accumulateChanges({
      version: 2,
      updatedIds: new Set(),
      deletedIds: new Set(["e2"]),
      leftIds: new Set(),
      geoChanged: false,
    });
    accumulateChanges(createChangeSet(3, ["e2"]));

    const entities2 = new Map([
      ["e1", createEntity("e1")],
      ["e2", createEntity("e2")],
    ]);
    const delta = buildDelta(entities2, new Set());
    expect(delta.entities).toHaveLength(1);
    expect(delta.entities[0]?.id).toBe("e2");
    expect(delta.removed).not.toContain("e2");
  });

  it("removes an entity that left the shown instant, and sends it again when it returns", () => {
    const entities = new Map([
      ["k12", createEntity("k12", 69.71, 19.03)],
      ["m3", createEntity("m3", 69.68, 18.94)],
    ]);

    accumulateChanges(createChangeSet(1, ["k12", "m3"]));
    buildDelta(entities, new Set());

    entities.delete("k12");
    accumulateChanges({ ...createChangeSet(2, []), leftIds: new Set(["k12"]) });
    const left = buildDelta(entities, new Set());

    expect(left.removed).toEqual(["k12"]);
    expect(left.entities).toEqual([]);

    entities.set("k12", createEntity("k12", 69.74, 19.11));
    accumulateChanges({ ...createChangeSet(3, ["k12"]), leftIds: new Set() });
    const back = buildDelta(entities, new Set());

    expect(back.removed).toEqual([]);
    expect(back.entities.map((entity) => entity.position)).toEqual([
      { lat: 69.74, lng: 19.11, alt: 0 },
    ]);
  });

  // Asserting only the true case passes even if the flag is hardcoded true, so
  // both outcomes have to come from the accumulated change.
  it.each([true, false])("tracks geoChanged=%s across accumulated changes", (geoChanged) => {
    const entities = new Map([["e1", createEntity("e1")]]);
    accumulateChanges(createChangeSet(1, ["e1"]));
    buildDelta(entities, new Set());

    accumulateChanges({
      version: 2,
      updatedIds: new Set(["e1"]),
      deletedIds: new Set(),
      leftIds: new Set(),
      geoChanged,
    });

    expect(buildDelta(entities, new Set()).geoChanged).toBe(geoChanged);
  });
});

// A vertex average and a bounding-box midpoint agree on any outline whose points
// are evenly spread, and two points can never tell them apart at all. Every
// fixture here is skewed in longitude so only the average lands on the answer.
describe("shapeCentroid", () => {
  it("averages a polygon that stays inside one world", () => {
    const centroid = shapeCentroid({
      type: "polygon",
      outer: [
        { lat: 0, lng: 10 },
        { lat: 1, lng: 11 },
        { lat: 4, lng: 24 },
      ],
    });

    // the bounding box is centred on 17, the vertices average 15
    expect(centroid?.lat).toBeCloseTo(5 / 3, 6);
    expect(centroid?.lng).toBeCloseTo(15, 6);
  });

  it("keeps a polygon spanning the antimeridian on its own side", () => {
    const centroid = shapeCentroid({
      type: "polygon",
      outer: [
        { lat: 0, lng: 179 },
        { lat: 0, lng: -179 },
        { lat: 2, lng: -175 },
      ],
    });

    // raw averaging gives -58.3. unwrapped the points are 179, 181, 185, whose
    // average is 181.667 and whose bounding box is centred on 182.
    expect(centroid?.lng).toBeCloseTo(-178.333_333, 5);
    expect(centroid?.lat).toBeCloseTo(2 / 3, 6);
  });

  it("wraps a centroid that lands past the antimeridian back into range", () => {
    const centroid = shapeCentroid({
      type: "polyline",
      points: [
        { lat: 0, lng: 178 },
        { lat: 0, lng: -179 },
        { lat: 0, lng: -174 },
      ],
    });

    // unwrapped 178, 181, 186: the average of 181.667 is past the antimeridian
    expect(centroid?.lng).toBeCloseTo(-178.333_333, 5);
  });
});

// The write and the read are separate paths over the same proto, and every loss
// they have had so far was invisible to a test of either side alone.
describe("writeDrawing then readDrawing", () => {
  const CENTRE = { type: "coordinate", position: { lat: 1, lng: 2 } } as const;
  const EDGE = { type: "coordinate", position: { lat: 1, lng: 2.01 } } as const;

  function roundTrip(
    kind: EditKind,
    points: readonly PathPoint[],
    rings?: number,
    radiusM?: number,
  ) {
    return readDrawing({
      id: "shape",
      controller: { id: CONTROLLER_ID },
      shape: writeDrawing(kind, points, rings, radiusM),
      metric: writeMetrics(kind, points, rings, radiusM),
    } as Entity);
  }

  it("keeps a two-point freeform distinct from a range and bearing", () => {
    expect(roundTrip("freeform", [CENTRE, EDGE])?.kind).toBe("freeform");
  });

  it("keeps a two-point range and bearing distinct from a freeform", () => {
    expect(roundTrip("range", [CENTRE, EDGE])?.kind).toBe("range");
  });

  it("keeps a ring set's count", () => {
    expect(roundTrip("rb-circle", [CENTRE, EDGE], 4)?.rings).toBe(4);
  });

  it("keeps a circle's authoritative radius", () => {
    expect(roundTrip("circle", [CENTRE, EDGE], undefined, 1234)?.radiusM).toBe(1234);
  });

  it.each([0, 6])("keeps an anchored vertex's snapshot at altitude %i", (alt) => {
    const anchored = {
      type: "entity",
      entityId: "track-1",
      lastKnownPosition: { lat: 4, lng: 5, alt },
    } as const;

    expect(roundTrip("range", [CENTRE, anchored])?.points[1]).toEqual(anchored);
  });

  // Two passes of the same geodesy land nanometres apart, so the corners are
  // compared with a tolerance rather than bit for bit.
  const corners = (shape: ReturnType<typeof roundTrip>) =>
    shape!.points.flatMap((point) =>
      point.type === "coordinate" ? [point.position.lat, point.position.lng] : [],
    );

  // Raw taps survive a round trip too, so idempotence alone proves nothing. The
  // third point has to be square to the first edge, which a raw tap is not.
  it("hands back corners rather than the taps that made them", () => {
    const skewed = { type: "coordinate", position: { lat: 1.01, lng: 2.05 } } as const;
    const read = roundTrip("rectangle", [CENTRE, EDGE, skewed]);
    const [a, b, c] = read!.points.flatMap((point) =>
      point.type === "coordinate" ? [point.position] : [],
    );

    expect(read?.kind).toBe("rectangle");
    const alongEdge = initialBearing(toGeoPoint(a!), toGeoPoint(b!));
    const intoDepth = initialBearing(toGeoPoint(b!), toGeoPoint(c!));
    expect(Math.abs(((intoDepth - alongEdge + 540) % 360) - 180)).toBeCloseTo(90, 1);
  });

  it("rebuilds the same rectangle from the corners it handed back", () => {
    const skewed = { type: "coordinate", position: { lat: 1.01, lng: 2.05 } } as const;
    const read = roundTrip("rectangle", [CENTRE, EDGE, skewed]);
    const rebuilt = roundTrip("rectangle", read!.points);

    expect(corners(rebuilt)).toHaveLength(6);
    corners(rebuilt).forEach((value, index) => expect(value).toBeCloseTo(corners(read)[index]!, 9));
  });
});
