import type { Layer } from "@deck.gl/core";
import type { FeatureCollection } from "geojson";

import { drawingPreviewFeatures } from "../geometry/drawing-preview";
import type { ShapeWorkerClient } from "../geometry/shape-worker-client";
import {
  createBullseyeLayers,
  createCoverageLayer,
  createSelectionLayer,
  createSensorSectorLayer,
  createShapeLayer,
  prepareSectorData,
  type SectorRenderData,
} from "../layers";
import { createLabelLayers } from "../layers/label-layer";
import {
  buildMarkerLayers,
  type MarkerBuilder,
  type MarkerEntities,
} from "../layers/marker-layers";
import { createPathLayers, pathFillColor, pathLineColor } from "../layers/path-layer";
import {
  downgradeHiddenPathAnchors,
  isPathLegible,
  type PathLayerData,
  type PathProjector,
} from "../layers/path-logic";
import type {
  BaseLayer,
  EntityFilter,
  EntityLookup,
  GeoPosition,
  ShapeFeature,
  ShapeProperties,
} from "../types";
import type { GeodesicViewport } from "../utils/geodesic-path";
import { groundMetersPerPx, SCALE_BAR_MAX_PX } from "../utils/scale-bar";
import { shapeToFeatures } from "../utils/shape-to-geojson";
import { isShapeVisible, type ShapeVisibilityContext } from "../utils/shape-visibility";
import {
  type DrawnSide,
  entityById,
  type Promoted,
  sideEntities,
  sideLookup,
} from "./entity-table";
import { drawnMarkerSource, type Grouping, type MarkerContext } from "./marker-grouping";

const SECTOR_MIN_ZOOM = 12;

// what React owns and the layers read, and none of it is entity data
export type LayerUi = {
  filter: EntityFilter;
  coverageVisible: boolean;
  shapesVisible: boolean;
  trackHistoryVisible: boolean;
  zoom: number;
  samplingViewport: GeodesicViewport | undefined;
  // an online base layer name, or null for an offline basemap, which paths draw over as on "dark"
  baseLayer: BaseLayer | null;
  colorScheme: "dark" | "light";
  fontLoaded: boolean;
  gridLayers: readonly Layer[];
  gridLabelLayers: readonly Layer[];
  // false while the bullseye tool is active
  pickable: boolean;
  placementActive: boolean;
  editablePathId: string | null;
  bullseyeCenter: GeoPosition | null;
  overlapOffsets: Map<string, [number, number]> | null;
  openAssemblyId: string | null;
  // builds the paths from the drawn entities they anchor on, so a path end moves with its marker
  buildPathData: (entities: EntityLookup) => PathLayerData | null;
  onEntityClick: (id: string) => boolean;
  onClusterClick: (clusterId: string, lat: number, lng: number, expansionZoom: number) => boolean;
  onOverlapSpread: (offsets: Map<string, [number, number]>) => void;
  onAssemblyExpand: (rootId: string) => void;
  onShapeClick: (id: string) => boolean;
  onPathClick: (id: string) => boolean;
};

type GroundPoint = { lat: number; lng: number; distanceTo(other: GroundPoint): number };

type MapProjection = PathProjector & { unproject(point: [number, number]): GroundPoint };

export type MapViewport = {
  map: MapProjection | null;
  width: number;
  height: number;
};

export type DrawnLayers = {
  layers: Layer[];
  pathData: PathLayerData | null;
  pathAnchorIds: string[];
  renderedEntityIds: ReadonlySet<string>;
  openAssemblyClustered: boolean;
  selectedAssemblyId: string | null;
};

// Copied from maplibre's ScaleControl so ring gaps match the scale bar exactly.
function getDecimalRoundNum(d: number): number {
  const multiplier = Math.pow(10, Math.ceil(-Math.log(d) / Math.LN10));

  return Math.round(d * multiplier) / multiplier;
}

function getRoundNum(num: number): number {
  const pow10 = Math.pow(10, `${Math.floor(num)}`.length - 1);
  let d = num / pow10;
  d = d >= 10 ? 10 : d >= 5 ? 5 : d >= 3 ? 3 : d >= 2 ? 2 : d >= 1 ? 1 : getDecimalRoundNum(d);

  return pow10 * d;
}

// The entity shapes drawn, kept as one feature list and rebuilt only when a shape entity changed.
export function createShapeCollection() {
  const ids = new Set<string>();
  let features: ShapeFeature[] = [];

  return {
    features: () => features,
    commit: (drawn: DrawnSide, promoted: Promoted) => {
      let changed = promoted.fullRebuild;

      if (changed) ids.clear();

      for (const [id, { after }] of promoted.upserted) {
        if (after.shape) {
          ids.add(id);
          changed = true;
        } else if (ids.delete(id)) {
          changed = true;
        }
      }

      for (const id of promoted.removed.keys()) {
        if (ids.delete(id)) changed = true;
      }

      if (promoted.fullRebuild) {
        for (const entity of sideEntities(drawn)) if (entity.shape) ids.add(entity.id);
      }

      if (!changed) return;

      const next: ShapeFeature[] = [];

      for (const id of ids) {
        const entity = entityById(drawn, id);

        if (!entity?.shape) continue;

        next.push(
          ...shapeToFeatures(
            entity.id,
            entity.shape,
            entity.affiliation ?? "unknown",
            entity.isDrawn,
          ),
        );
      }

      features = next;
    },
  };
}

export function buildDrawnMarkers({
  drawn,
  grouping,
  context,
  ui,
  builder,
}: {
  drawn: DrawnSide;
  grouping: Grouping;
  context: MarkerContext;
  ui: LayerUi;
  builder: MarkerBuilder;
}) {
  const entities: MarkerEntities = {
    get: (id) => entityById(drawn, id),
    has: (id) => entityById(drawn, id) !== undefined,
    childrenOf: (rootId) => {
      const children = drawn.children.get(rootId);

      return children ? [...children] : undefined;
    },
  };

  return buildMarkerLayers(
    builder,
    {
      entities,
      filter: ui.filter,
      selectedId: drawn.view.selectedId,
      shapesVisible: ui.shapesVisible,
      detectionsVisible: drawn.view.detectionsVisible,
      clusteringEnabled: context.clusteringEnabled,
      zoom: ui.zoom,
      pickable: ui.pickable,
      placementActive: ui.placementActive,
      overlapOffsets: ui.overlapOffsets,
      openAssemblyId: ui.openAssemblyId,
      onEntityClick: ui.onEntityClick,
      onClusterClick: ui.onClusterClick,
      onOverlapSpread: ui.onOverlapSpread,
      onAssemblyExpand: ui.onAssemblyExpand,
    },
    drawnMarkerSource(drawn, grouping, context, Math.floor(ui.zoom)),
  );
}

export function buildDrawnLayers({
  drawn,
  grouping,
  context,
  ui,
  viewport,
  builder,
  shapes,
  shapeWorker,
}: {
  drawn: DrawnSide;
  grouping: Grouping;
  context: MarkerContext;
  ui: LayerUi;
  viewport: MapViewport;
  builder: MarkerBuilder;
  shapes: FeatureCollection<ShapeFeature["geometry"], ShapeProperties>["features"];
  shapeWorker: ShapeWorkerClient | null;
}): DrawnLayers {
  const { selectedId, detectionsVisible } = drawn.view;
  const baseLayer = ui.baseLayer ?? "dark";
  const integerZoom = Math.floor(ui.zoom);
  const map = viewport.map;
  const vpWidth = viewport.width;
  const vpHeight = viewport.height;

  const pathData = ui.buildPathData(sideLookup(drawn));

  const needsGroundScale =
    ui.bullseyeCenter !== null ||
    (pathData?.paths.some((path) => path.segments.length > 0) ?? false);

  let metersPerPx: number | null = null;

  if (map && needsGroundScale) {
    metersPerPx = groundMetersPerPx(map, vpWidth, vpHeight);
  }

  const pathAnchorIds = [
    ...new Set(
      (pathData?.paths ?? []).flatMap((path) =>
        isPathLegible(path, metersPerPx)
          ? path.vertices.flatMap((vertex) => (vertex.entityId ? [vertex.entityId] : []))
          : [],
      ),
    ),
  ];

  const markers = buildDrawnMarkers({ drawn, grouping, context, ui, builder });
  const { selectionData, labelData, labelText, coverageEntities, renderedEntityIds } = markers;
  const showSectors = integerZoom >= SECTOR_MIN_ZOOM && detectionsVisible;
  const coverageShapeIds = new Set<string>();
  const trackShapeIds = new Set<string>();
  const assemblyOutlineIds = new Set<string>();
  const visibleAssemblyOutlineIds = new Set<string>();

  for (const entity of sideEntities(drawn)) {
    if (entity.coverageEntityIds) {
      for (const coverageId of entity.coverageEntityIds) coverageShapeIds.add(coverageId);
    }

    if (entity.trackHistoryId) trackShapeIds.add(entity.trackHistoryId);

    if (entity.trackPredictionId) trackShapeIds.add(entity.trackPredictionId);

    if (!entity.assemblyOutlineIds) continue;

    const rootVisible = renderedEntityIds.has(entity.id);

    for (const id of entity.assemblyOutlineIds) {
      assemblyOutlineIds.add(id);

      if (rootVisible) visibleAssemblyOutlineIds.add(id);
    }
  }

  const coverageFeatures: ShapeFeature[] = [];

  for (const entity of coverageEntities) {
    if (!entity.coverageEntityIds) continue;

    if (!ui.coverageVisible && entity.id !== selectedId) continue;

    for (const coverageId of entity.coverageEntityIds) {
      const coverageEntity = entityById(drawn, coverageId);

      if (coverageEntity?.shape) {
        coverageFeatures.push(
          ...shapeToFeatures(
            coverageId,
            coverageEntity.shape,
            coverageEntity.affiliation ?? "unknown",
          ),
        );
      }
    }
  }

  const sectorData: SectorRenderData[] = [];

  if (showSectors) {
    for (const entity of coverageEntities) {
      const sector = prepareSectorData(entity, ui.colorScheme);

      if (sector) sectorData.push(sector);
    }
  }

  const selectedEntity = selectedId ? entityById(drawn, selectedId) : null;
  const selectedTrackShapeIds = new Set<string>();

  if (selectedEntity?.trackHistoryId) selectedTrackShapeIds.add(selectedEntity.trackHistoryId);

  if (selectedEntity?.trackPredictionId) {
    selectedTrackShapeIds.add(selectedEntity.trackPredictionId);
  }

  const shapeCtx: ShapeVisibilityContext = {
    coverageShapeIds,
    assemblyOutlineIds,
    visibleAssemblyOutlineIds,
    trackShapeIds,
    filter: ui.filter,
    selectedId,
    selectedTrackShapeIds,
    entities: { get: (id) => entityById(drawn, id) },
    detectionsVisible,
    trackHistoryVisible: ui.trackHistoryVisible,
    shapesVisible: ui.shapesVisible,
  };

  const samplingViewport = ui.samplingViewport;
  const localShapeFeatures: ShapeFeature[] = [];

  for (const path of pathData?.paths ?? []) {
    // The one still being placed is drawn imperatively, so it can follow the
    // pointer without waiting for a render.
    if (path.kind === "range" || path.id === pathData?.drawingId) continue;

    const stored = entityById(drawn, path.id);

    const prepared =
      path.id === ui.editablePathId
        ? undefined
        : shapeWorker?.prepared(path, ui.zoom, samplingViewport);

    const features = drawingPreviewFeatures(
      {
        path,
        zoom: ui.zoom,
        viewport: samplingViewport,
        affiliation: stored?.affiliation ?? "unclassified",
      },
      prepared,
    );

    const unresolved = path.vertices.some((vertex) => vertex.unresolved);
    localShapeFeatures.push(
      ...features.map((feature) =>
        unresolved
          ? { ...feature, properties: { ...feature.properties, lineStyle: "dashed" as const } }
          : feature,
      ),
    );
  }

  // Asked only after this build read the worker's geometry, since a request for the next bucket drops the
  // answer prepared for this one.
  if (samplingViewport) {
    shapeWorker?.request({
      paths: (pathData?.paths ?? [])
        .filter(
          (path) =>
            path.id !== pathData?.drawingId &&
            path.id !== ui.editablePathId &&
            (path.kind === "circle" || path.kind === "rb-circle" || path.kind === "rectangle"),
        )
        .map(({ id, kind, rings, vertices }) => ({
          id,
          kind,
          rings,
          vertices: vertices.map(({ position }) => ({ position })),
        })),
      zoom: Math.ceil(ui.zoom) + 1,
      viewport: samplingViewport,
    });
  }

  const localShapeIds = new Set(localShapeFeatures.map((f) => f.properties.id));

  const renderedShapes = localShapeIds.size
    ? [...shapes.filter((f) => !localShapeIds.has(f.properties.id)), ...localShapeFeatures]
    : shapes;

  const visibleShapes = renderedShapes.filter((f) =>
    isShapeVisible(f.properties.id, f.properties.affiliation, shapeCtx),
  );

  let bullseyeResult: ReturnType<typeof createBullseyeLayers> | null = null;

  if (ui.bullseyeCenter && map && metersPerPx !== null) {
    // The same projection and rounding as maplibre's ScaleControl.
    const y = vpHeight / 2;
    const left = map.unproject([0, y]);
    const right = map.unproject([SCALE_BAR_MAX_PX, y]);
    const maxMeters = left.distanceTo(right);
    const scaleBarDistanceM = getRoundNum(maxMeters);

    bullseyeResult = createBullseyeLayers({
      center: ui.bullseyeCenter,
      scaleBarDistanceM,
      metersPerPx,
      viewportWidth: vpWidth,
      viewportHeight: vpHeight,
      baseLayer,
    });
  }

  const pathRenderData = downgradeHiddenPathAnchors(pathData, renderedEntityIds);

  const layers: Layer[] = [
    ...ui.gridLayers,
    ...createCoverageLayer({
      data: coverageFeatures,
      visible: ui.coverageVisible || coverageFeatures.length > 0,
      baseLayer,
    }),
    createSensorSectorLayer({
      data: sectorData,
      visible: showSectors,
    }),
    ...createShapeLayer({
      drawnColor: pathLineColor(baseLayer),
      fillColor: pathFillColor(baseLayer),
      baseLayer,
      data: visibleShapes,
      visible: visibleShapes.length > 0,
      selectedId,
      onClick: ui.onShapeClick,
    }),
    ...(bullseyeResult?.layers ?? []),
    ...ui.gridLabelLayers,
    createSelectionLayer({
      data: selectionData,
    }),
    // A range and bearing never covers a symbol. The anchored ring is wider than an icon, so it
    // still reads from underneath.
    ...createPathLayers({
      data: pathRenderData,
      baseLayer,
      verticesPickable: true,
      metersPerPx,
      zoom: ui.zoom,
      viewport: samplingViewport,
      projector: map,
      onPathClick: ui.onPathClick,
      editablePathId: ui.editablePathId,
      selectedId,
    }),
    ...markers.layers,
    ...createLabelLayers(builder.labelGlyphs, {
      text: labelText,
      positions: labelData,
      visible: ui.fontLoaded && labelData.length > 0,
      baseLayer,
    }),
    ...(bullseyeResult ? [bullseyeResult.centerLayer] : []),
  ];

  return {
    layers,
    pathData,
    pathAnchorIds,
    renderedEntityIds,
    openAssemblyClustered: markers.openAssemblyClustered,
    selectedAssemblyId: markers.selectedAssemblyId,
  };
}
