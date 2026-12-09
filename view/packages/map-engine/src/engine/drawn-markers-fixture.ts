// Test support: the map engine with a worker that answers at once, so a test can draw one world and build its
// markers the way the layer renderer does.
import { createMarkerBuilder } from "../layers/marker-layers";
import type { Affiliation, EntityData } from "../types";
import { answerClusterRequest } from "./cluster-logic";
import { buildDrawnMarkers, type LayerUi } from "./drawn-layers";
import { encodeJson } from "./json";
import { type WireDelta, writeWireEntity } from "./map-delta";
import { createMapEngine } from "./map-engine";

export const ALL_TRACKS: Record<Affiliation, boolean> = {
  blue: true,
  red: true,
  neutral: true,
  unknown: true,
  unclassified: true,
};

const UI: LayerUi = {
  filter: { tracks: ALL_TRACKS, sensors: {} },
  coverageVisible: false,
  shapesVisible: true,
  trackHistoryVisible: false,
  zoom: 14.3,
  samplingViewport: undefined,
  baseLayer: "dark",
  colorScheme: "dark",
  fontLoaded: true,
  gridLayers: [],
  gridLabelLayers: [],
  pickable: true,
  placementActive: false,
  editablePathId: null,
  bullseyeCenter: null,
  overlapOffsets: null,
  openAssemblyId: null,
  buildPathData: () => null,
  onEntityClick: () => true,
  onClusterClick: () => true,
  onOverlapSpread: () => {},
  onAssemblyExpand: () => {},
  onShapeClick: () => true,
  onPathClick: () => true,
};

export type WorldOptions = {
  tracks?: Partial<Record<Affiliation, boolean>>;
  selectedId?: string | null;
  detectionsVisible?: boolean;
  shapesVisible?: boolean;
  clusteringEnabled?: boolean;
  unclusteredIds?: readonly string[];
  zoom?: number;
  openAssemblyId?: string | null;
  overlapOffsets?: Map<string, [number, number]> | null;
};

export function drawWorld(entities: EntityData[], options: WorldOptions = {}) {
  const {
    tracks,
    selectedId = null,
    detectionsVisible = true,
    shapesVisible = true,
    clusteringEnabled = true,
    unclusteredIds = [],
    zoom = 14.3,
    openAssemblyId = null,
    overlapOffsets = null,
  } = options;

  const filter = { tracks: { ...ALL_TRACKS, ...tracks }, sensors: {} };

  const engine = createMapEngine({
    renderer: { commit: () => true, redraw: () => true, publish: () => {} },
    onDrawn: () => {},
    onDeltaFailed: (seq) => {
      throw new Error(`the map dropped delta ${seq}`);
    },
    createClusterWorker: ({ onAnswer }) => ({
      post: (request) => onAnswer(answerClusterRequest(request)),
      dispose: () => {},
    }),
  });

  engine.setIntegerZoom(Math.floor(zoom));
  engine.setMarkerUi({
    tracks: filter.tracks,
    shapesVisible,
    clusteringEnabled,
    unclusteredIds: new Set(unclusteredIds),
  });
  // bridge chunks no larger than one slice, so the whole world applies before this returns
  const CHUNK = 2000;

  for (let start = 0, seq = 1; start === 0 || start < entities.length; start += CHUNK, seq++) {
    engine.applyDelta(
      encodeJson<WireDelta>({
        geoChanged: true,
        entities: entities.slice(start, start + CHUNK).map(writeWireEntity),
        removed: [],
        fullRebuild: start === 0,
        view: { detectionsVisible, selectedId, trackedId: null },
        moreChunks: start + CHUNK < entities.length,
      }),
      seq,
    );
  }

  const { side, grouping, context } = engine.drawn();

  return {
    side,
    grouping,
    context,
    ui: { ...UI, filter, shapesVisible, zoom, openAssemblyId, overlapOffsets },
  };
}

export function renderMarkers(
  entities: EntityData[],
  options: WorldOptions = {},
  onAtlasReady: () => void = () => {},
) {
  const { side, grouping, context, ui } = drawWorld(entities, options);

  return buildDrawnMarkers({
    drawn: side,
    grouping,
    context,
    ui,
    builder: createMarkerBuilder(onAtlasReady),
  });
}
