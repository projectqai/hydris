import { create } from "@bufbuild/protobuf";
import type { EditKind, PathPoint } from "@hydris/map-engine/types";
import { type Entity, EntitySchema } from "@projectqai/proto/world";
import { describe, expect, it, vi } from "vitest";

vi.mock("../../../../lib/api/world-client", () => ({ worldClient: {} }));

import { CONTROLLER_ID } from "../../../../lib/api/controller-id";
import { writeDrawing } from "../../../../lib/api/write-drawing";
import { resolveRadialItems } from "./resolve-items";

const POINTS: PathPoint[] = [
  { type: "coordinate", position: { lat: 48.1, lng: 11.2 } },
  { type: "coordinate", position: { lat: 48.7, lng: 12.4 } },
  { type: "coordinate", position: { lat: 47.9, lng: 13.1 } },
];

function drawing(kind: EditKind): Entity {
  return {
    id: `${kind}-1`,
    controller: { id: CONTROLLER_ID },
    shape: writeDrawing(kind, POINTS, 3),
  } as Entity;
}

const TASKABLES = Array.from(
  { length: 5 },
  (_, index) => ({ id: `task-${index}`, taskable: { label: `Task ${index}` } }) as Entity,
);

const PLUGIN_CONTROLLER = { node: "node-7f3a", origin: "plugin.cbrn" };
const GEO = { latitude: 52.37, longitude: 13.495 };
const SYMBOL = { milStd2525C: "SUGP------" };

describe("resolveRadialItems", () => {
  it("offers Move for every drawn kind and leaves three taskable slices", () => {
    for (const kind of ["range", "freeform", "circle", "rb-circle", "rectangle"] as const) {
      expect(resolveRadialItems(drawing(kind), TASKABLES, true).map((item) => item.id)).toEqual([
        "task:task-0",
        "task:task-1",
        "task:task-2",
        "built-in:move",
        "built-in:edit",
        "built-in:delete",
      ]);
    }
  });

  it("offers Delete for a plugin's detection but not for its track", () => {
    const detection = create(EntitySchema, {
      id: "hazard-1",
      controller: PLUGIN_CONTROLLER,
      detection: {},
      geo: GEO,
      symbol: SYMBOL,
      shape: { geometry: { planar: { plane: { case: "circle", value: { radiusM: 300 } } } } },
    });

    const track = create(EntitySchema, {
      id: "track-1",
      controller: PLUGIN_CONTROLLER,
      track: { tracker: "plugin.radar" },
      geo: GEO,
      symbol: SYMBOL,
    });

    expect(resolveRadialItems(detection, TASKABLES, true).map((item) => item.id)).toEqual([
      "task:task-0",
      "task:task-1",
      "task:task-2",
      "built-in:follow",
      "built-in:reposition",
      "built-in:delete",
    ]);
    expect(resolveRadialItems(track, TASKABLES, true).map((item) => item.id)).toEqual([
      "task:task-0",
      "task:task-1",
      "task:task-2",
      "task:task-3",
      "built-in:follow",
      "built-in:reposition",
    ]);
  });

  it("offers only Delete for a polygon under our controller that no tool drew", () => {
    const corners = [
      { lat: 48.1, lng: 11.2 },
      { lat: 48.7, lng: 12.4 },
      { lat: 47.9, lng: 13.1 },
      { lat: 47.6, lng: 11.9 },
    ];

    const polygon = create(EntitySchema, {
      id: "imported-1",
      controller: { id: CONTROLLER_ID },
      shape: {
        geometry: {
          planar: {
            plane: {
              case: "polygon",
              value: {
                outer: {
                  points: [...corners, ...corners.slice(0, 1)].map((corner) => ({
                    latitude: corner.lat,
                    longitude: corner.lng,
                  })),
                },
                holes: [],
              },
            },
          },
        },
      },
    });

    expect(resolveRadialItems(polygon, [], true).map((item) => item.id)).toEqual([
      "built-in:delete",
    ]);
  });
});
