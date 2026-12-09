import type { ActiveTool } from "@hydris/map-engine/adapters/maplibre";
import {
  capturePathRadius,
  type MapPath,
  movePathVertex,
} from "@hydris/map-engine/geometry/rendered-paths";
import type { DrawingKind, EditKind, GeoPosition, PathPoint } from "@hydris/map-engine/types";
import type { PaneId } from "@hydris/ui/layout/types";
import type { Entity } from "@projectqai/proto/world";
import { create } from "zustand";

import {
  DEFAULT_RINGS,
  endsOnADuplicate,
  hasEnoughPoints,
  placementEnds,
  pointsRemaining,
  TOOL,
} from "../utils/map-paths";
import { useEntityStore } from "./entity-store";
import { mapEngineActions } from "./map-engine-store";

export type { MapPath };

export type ToolId = "range" | "bullseye" | DrawingKind;

type CameraView = ReturnType<typeof mapEngineActions.getView>;

export type CoordDraft = { latitude: number; longitude: number; altitude?: number };

export type PlacementOptions = {
  recenter?: boolean;
  recenterAt?: GeoPosition;
  onConfirm?: (position: GeoPosition) => Promise<void>;
};

export type PlacementMode = {
  kind: "placement";
  id: number;
  entity: Entity;
  onConfirm: PlacementOptions["onConfirm"];
  cameraBefore: CameraView;
  coordEntry: CoordDraft | null;
  pendingAltitude: number | null;
  confirming: boolean;
};

export type CustomizeMode = {
  kind: "customize";
  swapSourceId: PaneId | null;
};

type DrawingPath = MapPath & { kind: DrawingKind };

type EditMode = { kind: "edit"; shape: MapPath; history: readonly MapPath[] };

export type MapMode =
  | { kind: "idle" }
  | { kind: "range"; path: MapPath }
  | { kind: "drawing"; path: DrawingPath }
  | { kind: "bullseye" }
  | EditMode
  | PlacementMode
  | CustomizeMode;

export type ModeKind = MapMode["kind"];

type FadingKind = "placement" | "customize";

type Fading<M> = { mode: M; token: number };

// Placement and customize end with a 220 ms fade, and the operator sees them until it finishes. An
// ended mode that is still fading sits here. Both can fade at once. The token lets only the latest
// fade settle it.
type Leaving = {
  placement: Fading<PlacementMode> | null;
  customize: Fading<CustomizeMode> | null;
};

export type ModeRequest =
  | {
      kind: "edit";
      entityId: string;
      shape: { kind: EditKind; points: readonly PathPoint[]; rings?: number; radiusM?: number };
    }
  | { kind: "placement"; entity: Entity; options?: PlacementOptions }
  | { kind: "customize" };

export type FinishedEdit = {
  entityId: string;
  kind: EditKind;
  points: PathPoint[];
  rings?: number;
  radiusM?: number;
};

export type Finished =
  | { kind: "path"; path: MapPath }
  | { kind: "edit"; edit: FinishedEdit }
  | null;

export type ModeFader = {
  in: (kind: FadingKind) => void;
  out: (kind: FadingKind, done: () => void) => void;
};

export type MapModeState = {
  mode: MapMode;
  leaving: Leaving;
  paths: readonly MapPath[];
  bullseye: GeoPosition | null;

  toggleTool: (tool: ToolId) => void;
  enter: (request: ModeRequest) => void;
  exit: (kind?: Exclude<ModeKind, "idle">) => void;

  placePoint: (point: PathPoint) => Finished;
  finish: () => Finished;
  finishByGesture: () => Finished;
  undo: () => boolean;
  setRings: (rings: number) => void;
  movePoint: (pathId: string, index: number, point: PathPoint) => void;
  insertPoint: (pathId: string, sourceIndex: number, point: PathPoint) => void;
  updatePlacement: (patch: Partial<Pick<PlacementMode, "coordEntry" | "pendingAltitude">>) => void;
  confirmPlacement: (
    save: (placement: PlacementMode, view: CameraView) => Promise<void>,
  ) => Promise<void>;
  abortPlacement: () => void;
  toggleSwapSource: (paneId: PaneId) => void;
  clearSwapSource: () => void;

  clearBullseye: () => void;
  markSaved: (pathId: string, entityId: string) => void;
  removePath: (pathId: string) => void;
  updateAnchorPositions: (positions: ReadonlyMap<string, GeoPosition>) => void;
  resetWorld: () => void;
};

const IDLE: MapMode = { kind: "idle" };

const NO_LEAVING: Leaving = { placement: null, customize: null };

// entering these runs the other mode's exit again when it is already fading, restarting its fade
const RESTARTS_FADE: Record<ModeRequest["kind"], FadingKind> = {
  edit: "placement",
  customize: "placement",
  placement: "customize",
};

let rangeSequence = 0;
let drawingSequence = 0;
let placementSequence = 0;

function createPath<K extends EditKind>(kind: K): MapPath & { kind: K } {
  const id = kind === "range" ? String(++rangeSequence) : `drawing-${++drawingSequence}`;

  return {
    id,
    kind,
    points: [],
    ...(TOOL[kind].rings ? { rings: DEFAULT_RINGS } : {}),
  };
}

function armTool(tool: ToolId): MapMode {
  if (tool === "range") return { kind: "range", path: createPath("range") };

  if (tool === "bullseye") return { kind: "bullseye" };

  return { kind: "drawing", path: createPath(tool) };
}

function withPath(mode: Extract<MapMode, { kind: "range" | "drawing" }>, path: MapPath): MapMode {
  return mode.kind === "range"
    ? { kind: "range", path }
    : { kind: "drawing", path: { ...path, kind: mode.path.kind } };
}

function finishedEdit(shape: MapPath): FinishedEdit {
  return {
    entityId: shape.id,
    kind: shape.kind,
    points: shape.points,
    ...(shape.rings === undefined ? {} : { rings: shape.rings }),
    ...(shape.radiusM === undefined ? {} : { radiusM: shape.radiusM }),
  };
}

function followAnchors(path: MapPath, positions: ReadonlyMap<string, GeoPosition>): MapPath {
  if (path.kind !== "range") return path;

  let changed = false;

  const points = path.points.map((point) => {
    if (point.type !== "entity") return point;

    const position = positions.get(point.entityId);

    if (!position) return point;

    const last = point.lastKnownPosition;

    if (last?.lat === position.lat && last.lng === position.lng && last.alt === position.alt) {
      return point;
    }

    changed = true;

    return { ...point, lastKnownPosition: position };
  });

  return changed ? { ...path, points } : path;
}

// an anchored point has no stored position, so geometry changes resolve it against wherever its
// entity is now
export function liveAnchors(points: readonly PathPoint[]): ReadonlyMap<string, GeoPosition> {
  const entities = useEntityStore.getState().entities;
  const positions = new Map<string, GeoPosition>();

  for (const point of points) {
    if (point.type !== "entity") continue;

    const geo = entities.get(point.entityId)?.geo;

    if (geo) {
      positions.set(point.entityId, {
        lat: geo.latitude,
        lng: geo.longitude,
        alt: geo.altitude,
      });
    }
  }

  return positions;
}

let currentFader: ModeFader | null = null;
let fadeToken = 0;

type Effects = (() => void)[];

function fadeOut(mode: PlacementMode | CustomizeMode, leaving: Leaving, effects: Effects): Leaving {
  const fader = currentFader;

  if (!fader) {
    return mode.kind === "placement"
      ? { ...leaving, placement: null }
      : { ...leaving, customize: null };
  }

  const token = ++fadeToken;

  effects.push(() => fader.out(mode.kind, () => settle(mode.kind, token)));

  return mode.kind === "placement"
    ? { ...leaving, placement: { mode, token } }
    : { ...leaving, customize: { mode, token } };
}

function leave(from: MapMode, leaving: Leaving, effects: Effects): Leaving {
  return from.kind === "placement" || from.kind === "customize"
    ? fadeOut(from, leaving, effects)
    : leaving;
}

function fadeIn(kind: FadingKind, effects: Effects) {
  effects.push(() => currentFader?.in(kind));
}

function settle(kind: FadingKind, token: number) {
  useMapModeStore.setState((state) =>
    state.leaving[kind]?.token === token ? { leaving: { ...state.leaving, [kind]: null } } : state,
  );
}

function shownCustomize(state: MapModeState): CustomizeMode | null {
  return state.mode.kind === "customize" ? state.mode : (state.leaving.customize?.mode ?? null);
}

function withCustomize(
  state: MapModeState,
  customize: CustomizeMode,
): Pick<MapModeState, "mode" | "leaving"> {
  const fading = state.leaving.customize;

  return state.mode.kind === "customize" || !fading
    ? { mode: customize, leaving: state.leaving }
    : {
        mode: state.mode,
        leaving: { ...state.leaving, customize: { ...fading, mode: customize } },
      };
}

export const useMapModeStore = create<MapModeState>()((set, get) => {
  const commit = (next: Partial<MapModeState> | null, effects: Effects) => {
    if (next) set(next);

    for (const effect of effects) effect();
  };

  const patchPlacement = (
    patch: Partial<Pick<PlacementMode, "coordEntry" | "pendingAltitude" | "confirming">>,
  ) => {
    const state = get();
    const fading = state.leaving.placement;

    if (state.mode.kind === "placement") {
      set({ mode: { ...state.mode, ...patch } });

      return;
    }

    if (fading) {
      set({
        leaving: {
          ...state.leaving,
          placement: { ...fading, mode: { ...fading.mode, ...patch } },
        },
      });
    }
  };

  return {
    mode: IDLE,
    leaving: NO_LEAVING,
    paths: [],
    bullseye: null,

    toggleTool: (tool) => {
      const state = get();

      if (tool === "bullseye" && state.bullseye !== null) {
        set({ bullseye: null });

        return;
      }

      const effects: Effects = [];
      const wasOn = selectArmedTool(state) === tool;

      commit(
        {
          mode: wasOn ? IDLE : armTool(tool),
          leaving: leave(state.mode, state.leaving, effects),
          bullseye: null,
        },
        effects,
      );
    },

    enter: (request) => {
      const state = get();
      const effects: Effects = [];
      const restarts = RESTARTS_FADE[request.kind];
      const fading = state.leaving[restarts];

      let leaving =
        fading && state.mode.kind !== restarts
          ? fadeOut(fading.mode, state.leaving, effects)
          : state.leaving;

      if (request.kind === "customize") {
        if (state.mode.kind === "customize") {
          fadeIn("customize", effects);
          commit(leaving === state.leaving ? null : { leaving }, effects);

          return;
        }

        const resumed = leaving.customize?.mode ?? { kind: "customize", swapSourceId: null };

        leaving = leave(state.mode, { ...leaving, customize: null }, effects);
        fadeIn("customize", effects);
        commit({ mode: resumed, leaving }, effects);

        return;
      }

      if (request.kind === "placement") {
        const { entity, options } = request;
        const cameraBefore = mapEngineActions.getView();

        const recenterAt =
          options?.recenterAt ??
          (options?.recenter && entity.geo
            ? { lat: entity.geo.latitude, lng: entity.geo.longitude }
            : undefined);

        leaving =
          state.mode.kind === "placement"
            ? { ...leaving, placement: null }
            : leave(state.mode, { ...leaving, placement: null }, effects);

        if (recenterAt) mapEngineActions.flyTo(recenterAt.lat, recenterAt.lng);

        fadeIn("placement", effects);
        commit(
          {
            mode: {
              kind: "placement",
              id: ++placementSequence,
              entity,
              onConfirm: options?.onConfirm,
              cameraBefore,
              coordEntry: null,
              pendingAltitude: null,
              confirming: false,
            },
            leaving,
            bullseye: null,
          },
          effects,
        );

        return;
      }

      const { entityId, shape } = request;

      // the map's paths effect compares serialized JSON, so this key order is part of the contract
      commit(
        {
          mode: {
            kind: "edit",
            shape: {
              id: entityId,
              kind: shape.kind,
              points: [...shape.points],
              rings: shape.rings,
              radiusM: shape.radiusM,
            },
            history: [],
          },
          leaving: leave(state.mode, leaving, effects),
          bullseye: null,
        },
        effects,
      );
    },

    exit: (kind) => {
      const state = get();
      const effects: Effects = [];
      const target = kind ?? state.mode.kind;

      if (target === "idle") return;

      if (state.mode.kind === target) {
        commit({ mode: IDLE, leaving: leave(state.mode, state.leaving, effects) }, effects);

        return;
      }

      if (target !== "placement" && target !== "customize") return;

      const fading = state.leaving[target];

      if (fading) commit({ leaving: fadeOut(fading.mode, state.leaving, effects) }, effects);
    },

    placePoint: (point) => {
      const { mode } = get();

      if (mode.kind === "bullseye") {
        if (point.type !== "coordinate") return null;

        set({ mode: IDLE, bullseye: { lat: point.position.lat, lng: point.position.lng } });

        return null;
      }

      if (mode.kind !== "range" && mode.kind !== "drawing") return null;

      if (mode.kind === "range" && placementEnds(mode.path)) return null;

      const anchors =
        mode.kind === "drawing" ? liveAnchors([...mode.path.points, point]) : new Map();

      const placed = { ...mode.path, points: [...mode.path.points, point] };

      if (!placementEnds(placed)) {
        set({ mode: withPath(mode, placed) });

        return null;
      }

      const finished = capturePathRadius(placed, anchors);

      set((state) => ({ mode: IDLE, paths: [...state.paths, finished] }));

      return { kind: "path", path: finished };
    },

    finish: () => {
      const { mode } = get();

      if (mode.kind === "edit") {
        set({ mode: IDLE });

        return mode.history.length > 0 ? { kind: "edit", edit: finishedEdit(mode.shape) } : null;
      }

      if (mode.kind !== "range" && mode.kind !== "drawing") return null;

      const finished = hasEnoughPoints(mode.path) ? mode.path : null;

      set((state) => ({ mode: IDLE, paths: finished ? [...state.paths, finished] : state.paths }));

      return finished ? { kind: "path", path: finished } : null;
    },

    finishByGesture: () => {
      const { mode } = get();

      if (mode.kind === "edit") return get().finish();

      if (mode.kind !== "drawing") return null;

      const path = endsOnADuplicate(mode.path)
        ? { ...mode.path, points: mode.path.points.slice(0, -1) }
        : mode.path;

      const finished = hasEnoughPoints(path) ? path : null;

      set((state) => ({ mode: IDLE, paths: finished ? [...state.paths, finished] : state.paths }));

      return finished ? { kind: "path", path: finished } : null;
    },

    undo: () => {
      const { mode } = get();

      if (mode.kind === "edit") {
        const previous = mode.history.at(-1);

        if (previous)
          set({ mode: { ...mode, shape: previous, history: mode.history.slice(0, -1) } });

        return true;
      }

      if (mode.kind !== "range" && mode.kind !== "drawing") return false;

      set({ mode: withPath(mode, { ...mode.path, points: mode.path.points.slice(0, -1) }) });

      return true;
    },

    setRings: (rings) => {
      const { mode } = get();

      if (mode.kind === "range" || mode.kind === "drawing") {
        set({ mode: withPath(mode, { ...mode.path, rings }) });

        return;
      }

      if (mode.kind !== "edit" || mode.shape.rings === undefined || mode.shape.rings === rings) {
        return;
      }

      set({
        mode: { ...mode, shape: { ...mode.shape, rings }, history: [...mode.history, mode.shape] },
      });
    },

    movePoint: (pathId, index, point) => {
      const { mode } = get();

      if (mode.kind === "edit" && mode.shape.id === pathId) {
        const { shape } = mode;

        if (!shape.points[index]) return;

        const moved = movePathVertex(shape, index, point, liveAnchors(shape.points));

        set({
          mode: {
            ...mode,
            shape: { ...shape, points: moved.points, radiusM: moved.radiusM },
            history: [...mode.history, shape],
          },
        });

        return;
      }

      if ((mode.kind === "range" || mode.kind === "drawing") && mode.path.id === pathId) {
        if (mode.path.points[index]) {
          set({ mode: withPath(mode, movePathVertex(mode.path, index, point)) });
        }

        return;
      }

      set((state) => ({
        paths: state.paths.map((path) =>
          path.id === pathId && path.points[index] ? movePathVertex(path, index, point) : path,
        ),
      }));
    },

    // a third point changes a stored range's inferred kind, while the other shapes derive geometry
    // from their fixed set of points
    insertPoint: (pathId, sourceIndex, point) => {
      const { mode } = get();

      if (
        mode.kind !== "edit" ||
        mode.shape.id !== pathId ||
        mode.shape.kind !== "freeform" ||
        sourceIndex < 0 ||
        sourceIndex >= mode.shape.points.length - 1
      ) {
        return;
      }

      const { shape } = mode;

      set({
        mode: {
          ...mode,
          shape: {
            ...shape,
            points: [
              ...shape.points.slice(0, sourceIndex + 1),
              point,
              ...shape.points.slice(sourceIndex + 1),
            ],
          },
          history: [...mode.history, shape],
        },
      });
    },

    updatePlacement: patchPlacement,

    // The bar stays up through the save and through the fade of a placement that has ended, so a
    // press then must not save. A save that ends after the operator starts another placement must
    // leave that one open.
    confirmPlacement: async (save) => {
      const { mode } = get();

      if (mode.kind !== "placement" || mode.confirming) return;

      patchPlacement({ confirming: true });
      await save(mode, mapEngineActions.getView());

      if (selectPlacement(get())?.id === mode.id) get().exit("placement");
    },

    abortPlacement: () => {
      const camera = selectPlacement(get())?.cameraBefore;

      if (camera) mapEngineActions.flyTo(camera.lat, camera.lng, undefined, undefined, camera.zoom);

      get().exit("placement");
    },

    toggleSwapSource: (paneId) => {
      const state = get();
      const customize = shownCustomize(state);

      if (!customize) return;

      set(
        withCustomize(state, {
          ...customize,
          swapSourceId: customize.swapSourceId === paneId ? null : paneId,
        }),
      );
    },

    clearSwapSource: () => {
      const state = get();
      const customize = shownCustomize(state);

      if (!customize?.swapSourceId) return;

      set(withCustomize(state, { ...customize, swapSourceId: null }));
    },

    clearBullseye: () => {
      if (get().bullseye !== null) set({ bullseye: null });
    },

    markSaved: (pathId, entityId) =>
      set((state) => ({
        paths: state.paths.map((path) =>
          path.id === pathId ? { ...path, savedAs: entityId } : path,
        ),
      })),

    removePath: (pathId) =>
      set((state) => ({ paths: state.paths.filter((path) => path.id !== pathId) })),

    updateAnchorPositions: (positions) =>
      set((state) => {
        let changed = false;

        const paths = state.paths.map((path) => {
          const followed = followAnchors(path, positions);

          if (followed !== path) changed = true;

          return followed;
        });

        const armed = selectArmedRange(state);
        const range = armed && followAnchors(armed, positions);

        if (!changed && range === armed) return state;

        return {
          ...(changed ? { paths } : {}),
          ...(range && range !== armed ? { mode: { kind: "range", path: range } } : {}),
        };
      }),

    resetWorld: () => {
      const { mode } = get();

      const next =
        mode.kind === "range" || mode.kind === "drawing"
          ? withPath(mode, createPath(mode.path.kind))
          : mode.kind === "edit" || mode.kind === "bullseye"
            ? IDLE
            : mode;

      set({ mode: next, paths: [], bullseye: null });
    },
  };
});

export function attachModeFader(fader: ModeFader): () => void {
  currentFader = fader;

  return () => {
    if (currentFader !== fader) return;

    currentFader = null;

    const { mode, leaving } = useMapModeStore.getState();
    const ends = mode.kind === "placement" || mode.kind === "customize";

    if (!ends && !leaving.placement && !leaving.customize) return;

    useMapModeStore.setState({ mode: ends ? IDLE : mode, leaving: NO_LEAVING });
  };
}

const WRITES_WHEN_DONE: ReadonlySet<ModeKind> = new Set(["placement", "edit", "range", "drawing"]);

// Confirmed on another world than it started on, the mode would write values the operator never saw.
useEntityStore.subscribe((state, prev) => {
  if ((state.historyAt === null) === (prev.historyAt === null)) return;

  const { mode, exit } = useMapModeStore.getState();

  if (WRITES_WHEN_DONE.has(mode.kind)) exit();
});

// Only a delete closes the edit or the placement, because an entity can be missing for a moment
// without being deleted.
useEntityStore.subscribe((state, prev) => {
  if (state.lastChange === prev.lastChange) return;

  const deleted = state.lastChange.deletedIds;
  const { mode, exit } = useMapModeStore.getState();

  if (mode.kind === "edit" && deleted.has(mode.shape.id)) exit("edit");

  const placement = selectPlacement(useMapModeStore.getState());

  if (placement && deleted.has(placement.entity.id)) exit("placement");
});

export function selectArmedTool(state: MapModeState): ToolId | null {
  const { mode } = state;

  if (mode.kind === "range" || mode.kind === "bullseye") return mode.kind;

  return mode.kind === "drawing" ? mode.path.kind : null;
}

export function selectActiveTool(state: MapModeState): ActiveTool {
  const { kind } = state.mode;

  return kind === "range" || kind === "bullseye" || kind === "drawing" ? kind : "none";
}

function inProgressPath(state: MapModeState): MapPath | undefined {
  const { mode } = state;

  return mode.kind === "range" || mode.kind === "drawing" ? mode.path : undefined;
}

export function selectDrawingId(state: MapModeState): string | null {
  return inProgressPath(state)?.id ?? null;
}

export function selectEditingEntityId(state: MapModeState): string | null {
  return state.mode.kind === "edit" ? state.mode.shape.id : null;
}

export function selectActiveShape(state: MapModeState): MapPath | null {
  const { mode } = state;

  if (mode.kind === "edit") return mode.shape.points.length > 0 ? mode.shape : null;

  return inProgressPath(state) ?? null;
}

export function selectArmedRange(state: MapModeState): MapPath | null {
  return state.mode.kind === "range" ? state.mode.path : null;
}

export function selectPlacement(state: MapModeState): PlacementMode | null {
  return state.mode.kind === "placement" ? state.mode : (state.leaving.placement?.mode ?? null);
}

export function selectIsPlacing(state: MapModeState): boolean {
  return state.mode.kind === "placement" || state.leaving.placement !== null;
}

export function selectIsCustomizing(state: MapModeState): boolean {
  return state.mode.kind === "customize" || state.leaving.customize !== null;
}

export function selectSwapSourceId(state: MapModeState): PaneId | null {
  return shownCustomize(state)?.swapSourceId ?? null;
}

export function selectPathPointCount(state: MapModeState): number {
  return inProgressPath(state)?.points.length ?? 0;
}

export function selectPathPointsRemaining(state: MapModeState): number | null {
  return pointsRemaining(inProgressPath(state));
}

export function selectPathRings(state: MapModeState): number | undefined {
  return inProgressPath(state)?.rings;
}

export function selectCanFinishPath(state: MapModeState): boolean {
  const path = inProgressPath(state);

  return path !== undefined && hasEnoughPoints(path);
}

export function selectEditKind(state: MapModeState): EditKind | null {
  return state.mode.kind === "edit" ? state.mode.shape.kind : null;
}

export function selectEditRings(state: MapModeState): number | undefined {
  return state.mode.kind === "edit" ? state.mode.shape.rings : undefined;
}

export function selectEditPending(state: MapModeState): boolean {
  return state.mode.kind === "edit" && state.mode.history.length > 0;
}

export function isShapeMode(
  mode: MapMode,
): mode is Extract<MapMode, { kind: "range" | "drawing" | "edit" }> {
  return mode.kind === "range" || mode.kind === "drawing" || mode.kind === "edit";
}
