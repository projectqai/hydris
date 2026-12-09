import { create } from "@bufbuild/protobuf";
import {
  collectRenderedPaths,
  type DragOverride,
  reconcileEditDragOverride,
} from "@hydris/map-engine/geometry/rendered-paths";
import type { EntityData, PathPoint } from "@hydris/map-engine/types";
import { destinationDegrees } from "@hydris/map-engine/utils/geodesic-circle";
import { geodesicDistance, initialBearing } from "@hydris/map-engine/utils/geodesy";
import { EntitySchema } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

vi.mock("../../../lib/api/world-client", () => ({ worldClient: {} }));

import { diffHistory } from "../utils/history-frame";
import { buildPathLayerData } from "../utils/path-layer-data";
import { useEntityStore } from "./entity-store";
import { useMapEngineStore } from "./map-engine-store";
import {
  attachModeFader,
  type MapPath,
  type ModeFader,
  selectActiveShape,
  selectActiveTool,
  selectArmedRange,
  selectArmedTool,
  selectDrawingId,
  selectEditingEntityId,
  selectEditPending,
  selectIsCustomizing,
  selectIsPlacing,
  selectPlacement,
  selectSwapSourceId,
  useMapModeStore,
} from "./map-mode-store";

const A = { type: "coordinate", position: { lat: 51.913, lng: -1.734 } } as const;
const B = { type: "coordinate", position: { lat: 52.407, lng: -1.218 } } as const;
const C = { type: "coordinate", position: { lat: 52.118, lng: -1.403 } } as const;
const D = { type: "coordinate", position: { lat: 51.788, lng: -1.592 } } as const;
const MOVED = { type: "coordinate", position: { lat: 52.236, lng: -1.071 } } as const;

const tower = create(EntitySchema, {
  id: "tower-3",
  geo: { latitude: 52.407, longitude: -1.218, altitude: 140 },
});

const relay = create(EntitySchema, {
  id: "relay-9",
  geo: { latitude: 51.913, longitude: -1.734, altitude: 87 },
});

const waiting: MapPath = { id: "4", kind: "range", points: [A, B], savedAs: "rb-4" };

const map = () => useMapModeStore.getState();

type FadeCall = { kind: "placement" | "customize"; done: () => void };

let fader: { ins: string[]; outs: FadeCall[]; detach: () => void } | null = null;

function attachFakeFader() {
  const ins: string[] = [];
  const outs: FadeCall[] = [];

  const port: ModeFader = {
    in: (kind) => ins.push(kind),
    out: (kind, done) => outs.push({ kind, done }),
  };

  fader = { ins, outs, detach: attachModeFader(port) };

  return fader;
}

function editRange(points: readonly PathPoint[] = [A, B], entityId = "shape-7") {
  map().enter({ kind: "edit", entityId, shape: { kind: "range", points } });
}

function viewAt(lat: number, lng: number, zoom: number) {
  useMapEngineStore.setState({ currentView: { lat, lng, zoom } });
}

beforeEach(() => {
  useMapModeStore.setState(useMapModeStore.getInitialState(), true);
  useMapEngineStore.setState(useMapEngineStore.getInitialState(), true);
  useEntityStore.getState().reset();
});

afterEach(() => {
  fader?.detach();
  fader = null;
});

describe("approved: Customize closes an active tool or edit", () => {
  it("drops an unfinished drawing and keeps waiting paths", () => {
    useMapModeStore.setState({ paths: [waiting] });
    map().toggleTool("freeform");
    map().placePoint(A);
    map().placePoint(B);

    map().enter({ kind: "customize" });

    expect(selectActiveShape(map()), "the drawing leaves the map").toBeNull();
    expect(selectActiveTool(map())).toBe("none");
    expect(map().paths, "a waiting finished path stays").toEqual([waiting]);
  });

  it("drops an unsaved edit without saving it", () => {
    editRange();
    map().movePoint("shape-7", 1, MOVED);

    map().enter({ kind: "customize" });

    expect(selectEditingEntityId(map())).toBeNull();
    expect(map().finish(), "nothing is left to save").toBeNull();
  });

  it.each([
    ["arming a tool", () => map().toggleTool("range")],
    ["starting an edit", () => editRange()],
    ["starting a placement", () => map().enter({ kind: "placement", entity: tower })],
  ])("removes a placed bullseye when %s", (_entry, enter) => {
    map().toggleTool("bullseye");
    map().placePoint(C);

    enter();

    expect(map().bullseye).toBeNull();
  });
});

describe("approved: a tool or edit ends placement and Customize", () => {
  it("ends placement on a tool without confirming or flying back, and arms the tool", () => {
    viewAt(52.6, -0.9, 8);
    const onConfirm = vi.fn(async () => {});
    map().enter({ kind: "placement", entity: tower, options: { recenter: true, onConfirm } });
    const flown = useMapEngineStore.getState().flyToTarget;

    map().toggleTool("range");

    expect(onConfirm).not.toHaveBeenCalled();
    expect(useMapEngineStore.getState().flyToTarget, "the camera stays").toBe(flown);
    expect(selectIsPlacing(map())).toBe(false);
    expect(selectActiveTool(map())).toBe("range");
  });

  it("keeps the placement showing for its fade, started at the press", () => {
    const { outs } = attachFakeFader();
    map().enter({ kind: "placement", entity: tower });

    map().toggleTool("freeform");

    expect(
      outs.map((call) => call.kind),
      "the 220 ms fade starts at the press",
    ).toEqual(["placement"]);
    expect(selectIsPlacing(map()), "crosshair and bar stay while fading").toBe(true);
    expect(selectArmedTool(map())).toBe("freeform");

    outs[0]?.done();

    expect(selectIsPlacing(map())).toBe(false);
  });

  it.each([
    ["an edit", () => editRange(), () => selectEditingEntityId(map()) === "shape-7"],
    ["a tool", () => map().toggleTool("circle"), () => selectArmedTool(map()) === "circle"],
  ])("ends Customize like Finish on %s", (_entry, enter, entered) => {
    const { outs } = attachFakeFader();
    map().enter({ kind: "customize" });
    map().toggleSwapSource("pane-2");

    enter();

    expect(outs.map((call) => call.kind)).toEqual(["customize"]);
    expect(entered()).toBe(true);
    expect(selectIsCustomizing(map()), "Customize shows until its fade ends").toBe(true);

    outs[0]?.done();

    expect(selectIsCustomizing(map())).toBe(false);
    expect(selectSwapSourceId(map()), "the swap pick dies with Customize").toBeNull();
  });
});

const RECORDED_AT = Date.UTC(2026, 10, 16, 6, 5);

async function showRecorded(at: number) {
  const { entities, applyHistory } = useEntityStore.getState();

  applyHistory(diffHistory(entities, [tower, relay], at));
  await new Promise((shown) => requestAnimationFrame(shown));
}

describe("switching between live and a recorded instant", () => {
  const WRITING_MODES = [
    ["a placement", "placement", () => map().enter({ kind: "placement", entity: tower })],
    [
      "a move",
      "placement",
      () => map().enter({ kind: "placement", entity: relay, options: { onConfirm: vi.fn() } }),
    ],
    ["an edit", "edit", () => editRange()],
    [
      "a drawing",
      "drawing",
      () => {
        map().toggleTool("freeform");
        map().placePoint(A);
      },
    ],
    [
      "a range and bearing",
      "range",
      () => {
        map().toggleTool("range");
        map().placePoint(A);
      },
    ],
  ] as const;

  it.each(WRITING_MODES)("ends %s started live", async (_mode, _kind, start) => {
    start();

    await showRecorded(RECORDED_AT);

    expect(map().mode.kind).toBe("idle");
    expect(selectIsPlacing(map()), "no placement left to confirm").toBe(false);
  });

  it.each(WRITING_MODES)(
    "keeps %s through seeking and ends it on going live",
    async (_mode, kind, start) => {
      await showRecorded(RECORDED_AT);
      start();

      await showRecorded(RECORDED_AT + 90_000);

      expect(map().mode.kind, "seeking stays on a recorded instant").toBe(kind);

      useEntityStore.getState().resumeLive();

      expect(map().mode.kind).toBe("idle");
      expect(map().finish(), "nothing is left to save").toBeNull();
    },
  );

  it.each([
    ["Customize", "customize", () => map().enter({ kind: "customize" })],
    ["an armed bullseye", "bullseye", () => map().toggleTool("bullseye")],
  ] as const)("keeps %s, which writes nothing", async (_mode, kind, start) => {
    start();

    await showRecorded(RECORDED_AT);
    useEntityStore.getState().resumeLive();

    expect(map().mode.kind).toBe(kind);
  });
});

describe("approved: a new placement starts fresh", () => {
  it("forgets the typed altitude and closes the coordinate form", () => {
    map().enter({ kind: "placement", entity: relay });
    map().updatePlacement({
      pendingAltitude: 1234,
      coordEntry: { latitude: 51.913, longitude: -1.734, altitude: 1234 },
    });

    map().enter({ kind: "placement", entity: tower });

    expect(selectPlacement(map())).toMatchObject({
      entity: { id: "tower-3" },
      pendingAltitude: null,
      coordEntry: null,
    });
  });

  it("forgets them when it starts during the previous placement's fade", () => {
    attachFakeFader();
    map().enter({ kind: "placement", entity: relay });
    map().updatePlacement({ pendingAltitude: 1234 });
    map().exit("placement");

    map().enter({ kind: "placement", entity: tower });

    expect(selectPlacement(map())).toMatchObject({
      entity: { id: "tower-3" },
      pendingAltitude: null,
    });
  });
});

describe("approved: one save per placement Confirm", () => {
  it("ignores Confirm pressed again during the save and during the fade", async () => {
    const { outs } = attachFakeFader();
    const write = Promise.withResolvers<void>();
    const save = vi.fn(() => write.promise);
    map().enter({ kind: "placement", entity: tower });

    const first = map().confirmPlacement(save);
    viewAt(52.236, -1.071, 11);
    const second = map().confirmPlacement(save);
    write.resolve();
    await Promise.all([first, second]);

    expect(selectIsPlacing(map()), "the bar is still fading out").toBe(true);
    await map().confirmPlacement(save);
    outs.at(-1)?.done();

    expect(save).toHaveBeenCalledOnce();
  });

  it.each([
    ["going to a recorded instant", () => showRecorded(RECORDED_AT)],
    ["Abort", () => map().abortPlacement()],
    ["arming a tool", () => map().toggleTool("rectangle")],
  ])("ignores Confirm pressed while %s fades the placement out", async (_ending, end) => {
    const { outs } = attachFakeFader();
    const save = vi.fn(async () => {});
    map().enter({ kind: "placement", entity: relay });

    await end();

    expect(selectIsPlacing(map()), "the bar is still fading out").toBe(true);
    await map().confirmPlacement(save);
    outs.at(-1)?.done();

    expect(save).not.toHaveBeenCalled();
  });

  it("leaves a placement started during the save open when the save ends", async () => {
    const write = Promise.withResolvers<void>();
    map().enter({ kind: "placement", entity: tower });

    const confirming = map().confirmPlacement(() => write.promise);
    map().enter({ kind: "placement", entity: relay });
    write.resolve();
    await confirming;

    expect(selectPlacement(map())?.entity.id).toBe("relay-9");
  });
});

describe("placement and Customize fades", () => {
  it("flies Abort back to the view from before the recenter", () => {
    viewAt(52.4, -1.2, 9);
    map().enter({
      kind: "placement",
      entity: tower,
      options: { recenterAt: { lat: 51.9, lng: -1.7 } },
    });
    viewAt(51.9, -1.7, 12);

    map().abortPlacement();

    expect(useMapEngineStore.getState().flyToTarget).toMatchObject({
      lat: 52.4,
      lng: -1.2,
      zoom: 9,
    });
    expect(selectIsPlacing(map())).toBe(false);
  });

  it("does not end the tool the operator moved on to when a slow Confirm exits", () => {
    map().enter({ kind: "placement", entity: tower });
    map().toggleTool("rectangle");

    map().exit("placement");

    expect(selectArmedTool(map())).toBe("rectangle");
  });

  it("settles only on the last of two exits during one fade", () => {
    const { outs } = attachFakeFader();
    map().enter({ kind: "placement", entity: tower });
    map().exit("placement");
    map().exit("placement");

    outs[0]?.done();

    expect(selectIsPlacing(map()), "the first fade was restarted").toBe(true);

    outs[1]?.done();

    expect(selectIsPlacing(map())).toBe(false);
  });

  it.each([
    ["an edit", "placement", () => editRange()],
    ["Customize", "placement", () => map().enter({ kind: "customize" })],
    ["a placement", "customize", () => map().enter({ kind: "placement", entity: relay })],
  ] as const)(
    "restarts the other mode's fade on entering %s, as the old exit did",
    (_entry, fading, enter) => {
      const { outs } = attachFakeFader();

      if (fading === "placement") map().enter({ kind: "placement", entity: tower });
      else map().enter({ kind: "customize" });
      map().toggleTool("range");

      enter();
      outs[0]?.done();

      const shown = () =>
        fading === "placement" ? selectIsPlacing(map()) : selectIsCustomizing(map());

      expect(outs.map((call) => call.kind)).toEqual([fading, fading]);
      expect(shown(), "the first fade was restarted").toBe(true);

      outs[1]?.done();

      expect(shown()).toBe(false);
    },
  );

  it("keeps the picked swap pane when Customize comes back during its fade", () => {
    const { outs } = attachFakeFader();
    map().enter({ kind: "customize" });
    map().toggleSwapSource("pane-3");
    map().exit("customize");

    map().enter({ kind: "customize" });
    outs[0]?.done();

    expect(selectIsCustomizing(map())).toBe(true);
    expect(selectSwapSourceId(map())).toBe("pane-3");
  });

  it("ends both at once without a fader, and on detach", () => {
    map().enter({ kind: "customize" });
    map().exit("customize");

    expect(selectIsCustomizing(map()), "no fader, no tail").toBe(false);

    const { detach } = attachFakeFader();
    map().enter({ kind: "placement", entity: tower });
    detach();

    expect(selectIsPlacing(map()), "the screen going away ends placement").toBe(false);
  });
});

describe("tool buttons", () => {
  it.each(["range", "rectangle"] as const)("turns an armed %s off without saving it", (tool) => {
    map().toggleTool(tool);
    map().placePoint(A);

    map().toggleTool(tool);

    expect(selectArmedTool(map())).toBeNull();
    expect(map().paths).toEqual([]);
  });

  it("replaces a drawing with another kind, dropping its points", () => {
    map().toggleTool("rectangle");
    map().placePoint(A);

    map().toggleTool("circle");

    expect(selectActiveShape(map())).toMatchObject({ kind: "circle", points: [] });
  });

  it("clears a placed bullseye during Customize and leaves Customize open", () => {
    const { outs } = attachFakeFader();
    map().toggleTool("bullseye");
    map().placePoint(D);
    map().enter({ kind: "customize" });
    map().toggleSwapSource("pane-2");

    map().toggleTool("bullseye");

    expect(map().bullseye).toBeNull();
    expect(outs, "no Customize fade starts").toEqual([]);
    expect(map().mode.kind).toBe("customize");
    expect(selectSwapSourceId(map()), "the swap pick survives").toBe("pane-2");
  });
});

describe("map clicks, Enter, Backspace and double click", () => {
  it("finishes a range at its second click into the waiting paths", () => {
    map().toggleTool("range");
    map().placePoint(A);

    const finished = map().placePoint(B);

    expect(finished?.kind === "path" && finished.path.points).toEqual([A, B]);
    expect(map().paths.at(-1)).toMatchObject({ kind: "range", points: [A, B] });
    expect(map().mode.kind).toBe("idle");
  });

  it("places the bullseye only on a coordinate", () => {
    map().toggleTool("bullseye");
    map().placePoint({ type: "entity", entityId: "trk-4" });

    expect(map().bullseye).toBeNull();

    map().placePoint(C);

    expect(map().bullseye).toEqual({ lat: 52.118, lng: -1.403 });
    expect(selectArmedTool(map())).toBeNull();
  });

  it("ends an edit on Enter with the moved vertex", () => {
    editRange();
    map().movePoint("shape-7", 1, MOVED);

    expect(map().finish()).toEqual({
      kind: "edit",
      edit: { entityId: "shape-7", kind: "range", points: [A, MOVED] },
    });
    expect(selectEditingEntityId(map())).toBeNull();
  });

  it("takes Backspace only in a shape mode", () => {
    expect(map().undo(), "idle leaves Backspace alone").toBe(false);

    map().toggleTool("freeform");
    map().placePoint(A);
    map().placePoint(B);

    expect(map().undo()).toBe(true);
    expect(selectActiveShape(map())?.points).toEqual([A]);
  });

  it("ignores a double click on a range", () => {
    map().toggleTool("range");
    map().placePoint(A);

    expect(map().finishByGesture()).toBeNull();
    expect(selectArmedTool(map())).toBe("range");
  });

  it("moves a vertex of the drawing in progress", () => {
    map().toggleTool("freeform");
    map().placePoint(A);
    map().placePoint(B);
    const id = selectDrawingId(map())!;

    map().movePoint(id, 0, MOVED);

    expect(selectActiveShape(map())?.points).toEqual([MOVED, B]);
  });
});

describe("waiting paths", () => {
  it("moves both closing points when the first corner moves", () => {
    useMapModeStore.setState({ paths: [{ id: "pinned", kind: "range", points: [A, B, C, A] }] });
    map().movePoint("pinned", 0, MOVED);

    expect(map().paths[0]?.points).toEqual([MOVED, B, C, MOVED]);
  });

  it("moves only a middle vertex in a closed ring", () => {
    useMapModeStore.setState({ paths: [{ id: "pinned", kind: "range", points: [A, B, C, A] }] });
    map().movePoint("pinned", 1, MOVED);

    expect(map().paths[0]?.points).toEqual([A, MOVED, C, A]);
  });

  it("marks a saved path and removes one by id", () => {
    useMapModeStore.setState({
      paths: [waiting, { id: "drawing-2", kind: "circle", points: [A, B] }],
    });

    map().markSaved("drawing-2", "circle-8");
    map().removePath("4");

    expect(map().paths).toEqual([
      { id: "drawing-2", kind: "circle", points: [A, B], savedAs: "circle-8" },
    ]);
  });
});

describe("range anchors", () => {
  it("updates entity anchors in waiting ranges", () => {
    useMapModeStore.setState({
      paths: [{ id: "pinned", kind: "range", points: [A, { type: "entity", entityId: "trk-4" }] }],
    });
    map().updateAnchorPositions(new Map([["trk-4", { lat: 52.3, lng: -1.1, alt: 5 }]]));

    expect(map().paths[0]?.points).toEqual([
      A,
      { type: "entity", entityId: "trk-4", lastKnownPosition: { lat: 52.3, lng: -1.1, alt: 5 } },
    ]);
  });

  it("follows the anchor of the armed range", () => {
    map().toggleTool("range");
    map().placePoint({ type: "entity", entityId: "trk-4" });

    map().updateAnchorPositions(new Map([["trk-4", { lat: 52.27, lng: -1.33 }]]));

    expect(selectArmedRange(map())?.points).toEqual([
      { type: "entity", entityId: "trk-4", lastKnownPosition: { lat: 52.27, lng: -1.33 } },
    ]);
  });

  it("retains an entity point's last known position while it is unresolved", () => {
    const entityPoint = {
      type: "entity",
      entityId: "trk-4",
      lastKnownPosition: { lat: 52.3, lng: -1.1 },
    } as const;

    useMapModeStore.setState({ paths: [{ id: "pinned", kind: "range", points: [entityPoint] }] });

    map().updateAnchorPositions(new Map());

    expect(map().paths[0]?.points).toEqual([entityPoint]);
  });

  it("does not refresh drawing anchor snapshots", () => {
    const entityPoint = {
      type: "entity",
      entityId: "trk-4",
      lastKnownPosition: { lat: 52.3, lng: -1.1 },
    } as const;

    useMapModeStore.setState({
      paths: [{ id: "circle", kind: "circle", points: [entityPoint, B] }],
    });

    map().updateAnchorPositions(new Map([["trk-4", { lat: 51.6, lng: -1.9 }]]));

    expect(map().paths[0]?.points).toEqual([entityPoint, B]);
  });

  it("returns the same state when an entity frame moves no anchor", () => {
    map().toggleTool("range");
    map().placePoint({ type: "entity", entityId: "trk-4" });
    useMapModeStore.setState({
      paths: [
        {
          id: "pinned",
          kind: "range",
          points: [
            A,
            { type: "entity", entityId: "trk-4", lastKnownPosition: { lat: 52.27, lng: -1.33 } },
          ],
        },
      ],
    });
    map().updateAnchorPositions(new Map([["trk-4", { lat: 52.27, lng: -1.33 }]]));
    const before = map();
    const listener = vi.fn();
    const unsubscribe = useMapModeStore.subscribe(listener);

    map().updateAnchorPositions(new Map([["trk-4", { lat: 52.27, lng: -1.33 }]]));
    unsubscribe();

    expect(map()).toBe(before);
    expect(listener).not.toHaveBeenCalled();
  });
});

describe("drawing paths", () => {
  it.each(["range", "circle", "rb-circle", "rectangle", "freeform"] as const)(
    "publishes the final %s point and completion together",
    (kind) => {
      map().toggleTool(kind);
      map().placePoint(A);

      if (kind === "rectangle" || kind === "freeform") map().placePoint(B);

      if (kind === "freeform") map().placePoint(C);
      const changed = vi.fn();
      const unsubscribe = useMapModeStore.subscribe(changed);

      try {
        const finished = map().placePoint(kind === "freeform" ? A : C);
        expect(finished).not.toBeNull();
        expect(changed).toHaveBeenCalledOnce();
        expect(changed.mock.calls[0]?.[0]).toMatchObject({
          mode: { kind: "idle" },
          paths: [finished?.kind === "path" && finished.path],
        });
      } finally {
        unsubscribe();
      }
    },
  );

  it("captures an anchored circle's live radius before awaiting its entity", () => {
    const live = { lat: 52.03, lng: -1.46 };
    useEntityStore.setState({
      entities: new Map([
        [
          "trk-4",
          create(EntitySchema, { id: "trk-4", geo: { latitude: 52.03, longitude: -1.46 } }),
        ],
      ]),
    });
    map().toggleTool("circle");
    map().placePoint({ type: "entity", entityId: "trk-4" });

    const finished = map().placePoint({
      type: "coordinate",
      position: destinationDegrees(live, 214.37, 2000),
    });

    const path = finished?.kind === "path" ? finished.path : null;
    expect(path?.radiusM).toBeCloseTo(2000, 6);
    expect(path?.points[0]).toEqual({
      type: "entity",
      entityId: "trk-4",
      lastKnownPosition: live,
    });
  });

  // The third point shares the first's longitude and the fourth its latitude, so a closure that only
  // looks at one of the two would end the shape early. The closing click is its own object, as from
  // a gesture.
  it("keeps taking points until a freeform closes on its first one", () => {
    const first = { type: "coordinate", position: { lat: 51.9, lng: -1.7 } } as const;
    const second = { type: "coordinate", position: { lat: 52.4, lng: -1.2 } } as const;
    const third = { type: "coordinate", position: { lat: 52.4, lng: -1.7 } } as const;
    const fourth = { type: "coordinate", position: { lat: 51.9, lng: -1.2 } } as const;
    const closing = { type: "coordinate", position: { lat: 51.9, lng: -1.7 } } as const;
    map().toggleTool("freeform");

    expect(map().placePoint(first)).toBeNull();
    expect(map().placePoint(second)).toBeNull();
    expect(map().placePoint(third)).toBeNull();
    expect(map().placePoint(fourth)).toBeNull();

    const closed = map().placePoint(closing);
    expect(closed?.kind === "path" && closed.path.points).toEqual([
      first,
      second,
      third,
      fourth,
      closing,
    ]);
    expect(selectArmedTool(map())).toBeNull();
  });

  // the two clicks are separate events, so the duplicate is an equal point, not the same object
  it("drops the duplicate a double-click leaves behind", () => {
    const secondClick = { type: "coordinate", position: { lat: 52.407, lng: -1.218 } } as const;
    map().toggleTool("freeform");
    map().placePoint(A);
    map().placePoint(B);
    map().placePoint(secondClick);

    const finished = map().finishByGesture();

    expect(finished?.kind === "path" && finished.path.points).toEqual([A, B]);
  });

  // A last point that moved on only one axis is still a point someone placed. Each axis alone has
  // to be enough to tell the two clicks apart.
  it.each([
    ["latitude", { type: "coordinate", position: { lat: 52.5, lng: -1.218 } } as const],
    ["longitude", { type: "coordinate", position: { lat: 52.407, lng: -1.4 } } as const],
  ])("keeps every point when the last one moved in %s", (_axis, last) => {
    map().toggleTool("freeform");
    map().placePoint(A);
    map().placePoint(B);
    map().placePoint(last);

    const finished = map().finishByGesture();

    expect(finished?.kind === "path" && finished.path.points).toEqual([A, B, last]);
  });

  it("changes the active ring count", () => {
    map().toggleTool("rb-circle");
    map().setRings(3);

    expect(selectActiveShape(map())?.rings).toBe(3);
  });
});

describe("shape edits", () => {
  // movePoint replaces the array, so a check that the caller's array is untouched after a move
  // passes even without a copy. The test mutates the caller's array instead.
  it("takes a working copy rather than the caller's array", () => {
    const points: PathPoint[] = [A, B];
    editRange(points);
    points[1] = MOVED;

    expect(selectActiveShape(map())?.points).toEqual([A, B]);
  });

  it("inserts and undoes a freeform vertex", () => {
    map().enter({
      kind: "edit",
      entityId: "freeform-1",
      shape: { kind: "freeform", points: [A, B, C] },
    });

    map().insertPoint("freeform-1", 0, MOVED);

    expect(selectActiveShape(map())?.points).toEqual([A, MOVED, B, C]);
    map().undo();
    expect(selectActiveShape(map())?.points).toEqual([A, B, C]);
  });

  it.each([
    ["range", 0],
    ["circle", 0],
    ["rectangle", 0],
    ["rb-circle", 0],
    ["freeform", -1],
    ["freeform", 1],
  ] as const)("rejects insertion into a %s at %s", (kind, index) => {
    map().enter({ kind: "edit", entityId: "shape-1", shape: { kind, points: [A, B] } });
    map().insertPoint("shape-1", index, MOVED);

    expect(selectActiveShape(map())?.points).toEqual([A, B]);
    expect(selectEditPending(map())).toBe(false);
  });

  it("saves nothing when ending an edit that changed nothing", () => {
    editRange();

    expect(map().finish()).toBeNull();
  });

  it("renders the stored freeform geometry after cancelling a vertex drag", () => {
    const stored = {
      id: "freeform-1",
      pathKind: "freeform",
      pathPoints: [
        { type: "coordinate", position: { lat: 43.4, lng: 39.1 } },
        { type: "coordinate", position: { lat: 42.7, lng: 40.4 } },
        { type: "coordinate", position: { lat: 43.5, lng: 41.0 } },
      ],
    } satisfies EntityData;

    const moved: PathPoint = { type: "coordinate", position: { lat: 42.5, lng: 40.2 } };

    const entities = new Map([[stored.id, stored]]);
    map().enter({
      kind: "edit",
      entityId: stored.id,
      shape: { kind: stored.pathKind, points: stored.pathPoints },
    });
    map().movePoint(stored.id, 1, moved);
    const editing = selectActiveShape(map())!;
    const editingId = selectEditingEntityId(map());
    const local: MapPath[] = [{ id: stored.id, kind: editing.kind, points: editing.points }];

    let dragOverride: DragOverride | null = {
      pathId: stored.id,
      sourceIndex: 1,
      point: moved,
    };

    dragOverride = reconcileEditDragOverride(local, editingId, dragOverride);
    const [preview] = collectRenderedPaths({ entities, local, editingId, dragOverride });

    if (!preview) throw new Error("missing edit preview");
    const previewData = buildPathLayerData(preview, new Map(), new Map());
    expect(previewData.segments[0]?.groundDistanceM).toBeCloseTo(134365.38301741873, 6);
    expect(previewData.segments[1]?.groundDistanceM).toBeCloseTo(128827.36029738876, 6);

    map().exit("edit");
    const cancelledId = selectEditingEntityId(map());
    dragOverride = reconcileEditDragOverride([], cancelledId, dragOverride, editingId);

    const [rendered] = collectRenderedPaths({
      entities,
      local: [],
      editingId: cancelledId,
      dragOverride,
    });

    expect(rendered?.points, "cancelled edit must render the stored geometry").toEqual(
      stored.pathPoints,
    );

    if (!rendered) throw new Error("missing stored freeform");
    const data = buildPathLayerData(rendered, new Map(), new Map());
    expect(data.segments[0]?.groundDistanceM).toBeCloseTo(131397.20426067853, 6);
    expect(data.segments[1]?.groundDistanceM).toBeCloseTo(101413.00641830111, 6);
  });
});

describe("circle edits", () => {
  // A hardcoded 90 degrees lands on an edge due east of an equatorial centre anyway. The fraction
  // matters too, because a whole degree survives rounding.
  const EDGE_BEARING = 214.37;
  const CENTRE = { type: "coordinate", position: { lat: 48, lng: 11 } } as const;

  const EDGE = {
    type: "coordinate",
    position: destinationDegrees(CENTRE.position, EDGE_BEARING, 1000),
  } as const;

  const MOVED_CENTRE = { type: "coordinate", position: { lat: 52, lng: -1 } } as const;

  function trackAt(lat: number, lng: number) {
    const track = create(EntitySchema, { id: "track-1", geo: { latitude: lat, longitude: lng } });

    useEntityStore.setState({ entities: new Map([["track-1", track]]) });
  }

  function editCircle(
    points: PathPoint[],
    radiusM?: number,
    rings?: number,
    kind = "circle" as const,
  ) {
    map().enter({ kind: "edit", entityId: "circle-1", shape: { kind, points, rings, radiusM } });
  }

  it("moves an anchored centre using the authoritative radius", () => {
    trackAt(0.5, 0.5);
    editCircle(
      [{ type: "entity", entityId: "track-1", lastKnownPosition: CENTRE.position }, EDGE],
      1000,
    );

    map().movePoint("circle-1", 0, MOVED_CENTRE);

    const shape = selectActiveShape(map())!;
    expect(radiusOf(shape.points)).toBeCloseTo(1000, 3);
    expect(bearingOf(shape.points)).toBeCloseTo(EDGE_BEARING, 6);
    expect(shape.radiusM).toBe(1000);
  });

  it("changes a ring set's count without moving its points", () => {
    map().enter({
      kind: "edit",
      entityId: "rb-circle-1",
      shape: { kind: "rb-circle", points: [CENTRE, EDGE], rings: 2 },
    });
    map().setRings(4);

    expect(selectActiveShape(map())?.rings).toBe(4);
    expect(map().finish()).toMatchObject({ edit: { points: [CENTRE, EDGE], rings: 4 } });
  });

  it("restores the previous ring count on undo", () => {
    map().enter({
      kind: "edit",
      entityId: "rb-circle-1",
      shape: { kind: "rb-circle", points: [CENTRE, EDGE], rings: 2 },
    });
    map().setRings(4);
    map().undo();

    expect(selectActiveShape(map())?.rings).toBe(2);
    expect(selectEditPending(map())).toBe(false);
  });

  describe("edit order", () => {
    const DRAWN = { lat: 48, lng: 11 };
    const LIVE = { lat: 49.2, lng: 12.4 };
    const ANCHORED = { type: "entity", entityId: "track-1", lastKnownPosition: DRAWN } as const;

    const ANCHORED_EDGE = {
      type: "coordinate",
      position: destinationDegrees(DRAWN, EDGE_BEARING, 1000),
    } as const;

    const MOVED_EDGE = {
      type: "coordinate",
      position: destinationDegrees(LIVE, EDGE_BEARING, 2000),
    } as const;

    beforeEach(() => trackAt(LIVE.lat, LIVE.lng));

    it("keeps the live-anchor radius the edge just set when the centre moves next", () => {
      editCircle([ANCHORED, ANCHORED_EDGE], 1000);
      map().movePoint("circle-1", 1, MOVED_EDGE);

      expect(selectActiveShape(map())?.radiusM).toBeCloseTo(2000, 3);

      map().movePoint("circle-1", 0, { type: "coordinate", position: { lat: 2, lng: 2 } });

      expect(radiusOf(selectActiveShape(map())!.points)).toBeCloseTo(2000, 3);
    });

    it("restores each radius when undos are interleaved with another centre move", () => {
      editCircle([ANCHORED, ANCHORED_EDGE], 1000);
      map().movePoint("circle-1", 1, MOVED_EDGE);
      map().movePoint("circle-1", 0, { type: "coordinate", position: { lat: 2, lng: 2 } });
      map().undo();

      expect(selectActiveShape(map())?.radiusM).toBeCloseTo(2000, 3);

      map().movePoint("circle-1", 0, { type: "coordinate", position: { lat: 3, lng: 3 } });
      map().undo();
      map().undo();

      expect(selectActiveShape(map())?.radiusM).toBe(1000);
      expect(selectActiveShape(map())?.points).toEqual([ANCHORED, ANCHORED_EDGE]);
    });
  });
});

describe("what MapPane reads", () => {
  const readsOf = () => {
    const state = map();

    return [
      state.paths,
      selectActiveShape(state),
      selectActiveTool(state),
      selectDrawingId(state),
      selectEditingEntityId(state),
      selectIsPlacing(state),
      state.bullseye,
      selectArmedRange(state),
    ];
  };

  it("does not change when Customize opens and closes", () => {
    useMapModeStore.setState({ paths: [waiting], bullseye: { lat: 52.118, lng: -1.403 } });
    const before = readsOf();

    map().enter({ kind: "customize" });
    const during = readsOf();
    map().exit("customize");
    const after = readsOf();

    for (const [index, value] of before.entries()) {
      expect(Object.is(during[index], value), `read ${index} while customizing`).toBe(true);
      expect(Object.is(after[index], value), `read ${index} after customizing`).toBe(true);
    }
  });

  it("pushes the same JSON as before for a drawing over a waiting path", () => {
    useMapModeStore.setState({ paths: [waiting] });
    map().toggleTool("rb-circle");
    map().placePoint(C);
    const shape = selectActiveShape(map());
    const id = selectDrawingId(map());

    expect(JSON.stringify(shape ? [...map().paths, shape] : map().paths)).toBe(
      `[{"id":"4","kind":"range","points":[{"type":"coordinate","position":{"lat":51.913,"lng":-1.734}},` +
        `{"type":"coordinate","position":{"lat":52.407,"lng":-1.218}}],"savedAs":"rb-4"},` +
        `{"id":"${id}","kind":"rb-circle","points":[{"type":"coordinate","position":{"lat":52.118,"lng":-1.403}}],"rings":1}]`,
    );
  });

  it("pushes the same JSON as before for an edited ring set", () => {
    map().enter({
      kind: "edit",
      entityId: "rb-5",
      shape: { kind: "rb-circle", points: [C, D], rings: 2, radiusM: 1500 },
    });
    const shape = selectActiveShape(map());

    expect(JSON.stringify(shape ? [...map().paths, shape] : map().paths)).toBe(
      `[{"id":"rb-5","kind":"rb-circle","points":[{"type":"coordinate","position":{"lat":52.118,"lng":-1.403}},` +
        `{"type":"coordinate","position":{"lat":51.788,"lng":-1.592}}],"rings":2,"radiusM":1500}]`,
    );
  });
});

describe("store notifications", () => {
  it.each([
    [
      "toggleTool",
      () => {
        attachFakeFader();
        map().enter({ kind: "placement", entity: tower });
      },
      () => map().toggleTool("range"),
    ],
    ["enter", () => editRange(), () => map().enter({ kind: "customize" })],
    [
      "exit",
      () => {
        attachFakeFader();
        map().enter({ kind: "customize" });
      },
      () => map().exit("customize"),
    ],
    [
      "finish",
      () => {
        editRange();
        map().movePoint("shape-7", 0, MOVED);
      },
      () => map().finish(),
    ],
    [
      "undo",
      () => {
        map().toggleTool("freeform");
        map().placePoint(A);
      },
      () => map().undo(),
    ],
  ])("%s notifies once", (_intent, arrange, act) => {
    arrange();
    const listener = vi.fn();
    const unsubscribe = useMapModeStore.subscribe(listener);

    act();
    unsubscribe();

    expect(listener).toHaveBeenCalledTimes(1);
  });
});

function bearingOf(points: readonly PathPoint[]) {
  const [a, b] = points;

  if (a?.type !== "coordinate" || b?.type !== "coordinate") return 0;

  return initialBearing(
    { latitude: a.position.lat, longitude: a.position.lng },
    { latitude: b.position.lat, longitude: b.position.lng },
  );
}

function radiusOf(points: readonly PathPoint[]) {
  const [a, b] = points;

  if (a?.type !== "coordinate" || b?.type !== "coordinate") return 0;

  return geodesicDistance(
    { latitude: a.position.lat, longitude: a.position.lng },
    { latitude: b.position.lat, longitude: b.position.lng },
  );
}
