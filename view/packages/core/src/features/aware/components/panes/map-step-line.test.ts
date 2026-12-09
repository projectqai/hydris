import type { EditKind, PathPoint } from "@hydris/map-engine/types";
import { describe, expect, it } from "vitest";

import type { MapMode } from "../../store/map-mode-store";
import { type MapStepLineState, resolveMapStepLine } from "./resolve-map-step-line";

const IDLE_STATE: MapStepLineState = { isPlacing: false, mode: { kind: "idle" } };

function placed(count: number): PathPoint[] {
  return Array.from({ length: count }, (_, i) => ({
    type: "coordinate",
    position: { lat: 51.9 + i * 0.13, lng: -1.7 + i * 0.29 },
  }));
}

function pathState(kind: EditKind, pointCount: number): MapStepLineState {
  const path = { id: "drawing-3", kind, points: placed(pointCount) };

  const mode: MapMode =
    kind === "range" ? { kind: "range", path } : { kind: "drawing", path: { ...path, kind } };

  return { isPlacing: false, mode };
}

function editState(kind: EditKind): MapStepLineState {
  return {
    isPlacing: false,
    mode: { kind: "edit", shape: { id: "drawing-5", kind, points: placed(3) }, history: [] },
  };
}

// restated by hand: importing the source strings would make this pass either way
const PATH_LINES = [
  {
    kind: "range",
    pointCount: 0,
    touch: "Tap the start point or a track",
    pointer: "Click the start point or a track",
  },
  {
    kind: "range",
    pointCount: 1,
    touch: "Tap the far point or a track",
    pointer: "Click the far point or a track",
  },
  {
    kind: "rb-circle",
    pointCount: 0,
    touch: "Tap the centre point",
    pointer: "Click the centre point",
  },
  {
    kind: "rb-circle",
    pointCount: 1,
    touch: "Tap to set the radius",
    pointer: "Click to set the radius",
  },
  {
    kind: "circle",
    pointCount: 0,
    touch: "Tap the centre point",
    pointer: "Click the centre point",
  },
  {
    kind: "circle",
    pointCount: 1,
    touch: "Tap the edge to set the radius",
    pointer: "Click the edge to set the radius",
  },
  {
    kind: "rectangle",
    pointCount: 0,
    touch: "Tap the first corner",
    pointer: "Click the first corner",
  },
  {
    kind: "rectangle",
    pointCount: 1,
    touch: "Tap the next corner",
    pointer: "Click the next corner",
  },
  {
    kind: "rectangle",
    pointCount: 2,
    touch: "Tap to set how deep",
    pointer: "Click to set how deep",
  },
  {
    kind: "freeform",
    pointCount: 0,
    touch: "Tap the first point",
    pointer: "Click the first point",
  },
  {
    kind: "freeform",
    pointCount: 1,
    touch: "Keep tapping to add points",
    pointer: "Keep clicking to add points",
  },
  {
    kind: "freeform",
    pointCount: 2,
    touch: "Tap the first point to close, or Finish for a line",
    pointer: "Click the first point to close, or Finish for a line",
  },
  {
    kind: "freeform",
    pointCount: 7,
    touch: "Tap the first point to close, or Finish for a line",
    pointer: "Click the first point to close, or Finish for a line",
  },
] as const satisfies readonly {
  kind: EditKind;
  pointCount: number;
  touch: string;
  pointer: string;
}[];

describe("resolveMapStepLine", () => {
  it("selects touch and pointer path copy from the number of placed points", () => {
    for (const { kind, pointCount, touch, pointer } of PATH_LINES) {
      expect(resolveMapStepLine(pathState(kind, pointCount), true)).toBe(touch);
      expect(resolveMapStepLine(pathState(kind, pointCount), false)).toBe(pointer);
    }
  });

  it.each([
    ["an edit", editState("freeform"), "Drag a handle or hold a segment to add a point"],
    [
      "bullseye placing",
      { isPlacing: false, mode: { kind: "bullseye" } },
      "Tap to place the bullseye",
    ],
    ["a drawing", pathState("rectangle", 2), "Tap to set how deep"],
  ] as const)("puts placement before %s", (_mode, state, own) => {
    expect(resolveMapStepLine({ ...state, isPlacing: true }, true)).toBe(
      "Pan the map, then Confirm",
    );
    expect(resolveMapStepLine(state, true)).toBe(own);
  });

  it("uses pointer copy for the bullseye", () => {
    expect(resolveMapStepLine({ isPlacing: false, mode: { kind: "bullseye" } }, false)).toBe(
      "Click to place the bullseye",
    );
  });

  it("uses the general edit instruction outside touch freeform edits", () => {
    expect(resolveMapStepLine(editState("freeform"), false)).toBe("Drag a handle");
    expect(resolveMapStepLine(editState("rectangle"), true)).toBe("Drag a handle");
  });

  it("renders nothing when no operation is active", () => {
    expect(resolveMapStepLine(IDLE_STATE, false)).toBeNull();
    expect(
      resolveMapStepLine(
        { isPlacing: false, mode: { kind: "customize", swapSourceId: null } },
        true,
      ),
    ).toBeNull();
  });
});
