"use dom";

import type { ActiveTool, MapActions, MapEngine } from "@hydris/map-engine/adapters/maplibre";
import { MapView as MapAdapter } from "@hydris/map-engine/adapters/maplibre";
import { decodeJson, encodeJson, type Json } from "@hydris/map-engine/engine/json";
import type { WireDelta } from "@hydris/map-engine/engine/map-delta";
import {
  collectRenderedPaths,
  hasDragLanded,
  livePositions,
  type MapPath,
  movePathVertex,
  reconcileEditDragOverride,
} from "@hydris/map-engine/geometry/rendered-paths";
import type {
  EntityFilter,
  EntityLookup,
  GeoPosition,
  MapInset,
  PathPoint,
} from "@hydris/map-engine/types";
import { geodesicDistance, slantRangeAndElevation } from "@hydris/map-engine/utils/geodesy";
import type { DOMProps } from "expo/dom";
import { type DOMImperativeFactory, useDOMImperativeHandle } from "expo/dom";
import { type Ref, useEffect, useRef, useState } from "react";

import { calculateVerticalRate, formatRangeReadout } from "./utils/format-kinematics";
import { arrivedPathIds } from "./utils/map-paths";
import { buildPathLayerData } from "./utils/path-layer-data";

export interface MapViewRef {
  zoomIn: () => void;
  zoomOut: () => void;
  flyTo: (lat: number, lng: number, alt?: number, duration?: number, zoom?: number) => void;
  pushDelta: (deltaJson: Json<WireDelta>, seq: number) => void;
  pushSettings: (
    baseLayer: string,
    filterJson: Json<EntityFilter>,
    coverageVisible: boolean,
    shapesVisible: boolean,
    trackHistoryVisible: boolean,
    clusteringEnabled: boolean,
    gridVisible: boolean,
  ) => void;
  pushBullseye: (centerJson: Json<GeoPosition> | null) => void;
  pushPaths: (
    pathsJson: Json<readonly MapPath[]>,
    drawingId: string | null,
    activeTool: ActiveTool,
    editablePathId: string | null,
  ) => void;
  pushHiddenLayers: (idsJson: Json<string[]>) => void;
  pushLayerOpacity: (json: Json<Record<string, number>>) => void;
}

type FlyToTarget = {
  lat: number;
  lng: number;
  alt?: number;
  duration?: number;
  zoom?: number;
  commandId: number;
} | null;

const NO_ENTITIES: EntityLookup = {
  get: () => undefined,
  has: () => false,
  values: () => [],
};

function getRangePreviewLabel(source: GeoPosition, target: GeoPosition): string {
  const sourceGeo = { latitude: source.lat, longitude: source.lng };
  const targetGeo = { latitude: target.lat, longitude: target.lng };
  const slantDistanceM =
    source.alt === undefined || target.alt === undefined
      ? null
      : slantRangeAndElevation(
          { ...sourceGeo, altitude: source.alt },
          { ...targetGeo, altitude: target.alt },
        ).slantDistanceM;
  return formatRangeReadout(geodesicDistance(sourceGeo, targetGeo), slantDistanceM);
}

type MapViewProps = {
  ref: Ref<MapViewRef>;
  filterJson?: Json<EntityFilter>;
  flyToTarget?: FlyToTarget;
  baseLayer?: string;
  apiBase: string;
  colorScheme?: "dark" | "light";
  bgColor?: string;
  initialLat?: number;
  initialLng?: number;
  initialZoom?: number;
  coverageVisible?: boolean;
  shapesVisible?: boolean;
  trackHistoryVisible?: boolean;
  clusteringEnabled?: boolean;
  gridVisible?: boolean;
  mapInsets?: MapInset[];
  isPlacing?: boolean;
  placementCoordColors?: { bg: string; border: string; text: string };
  onEntityClick?: (id: string | null) => Promise<void>;
  onMapClick?: (pointJson: Json<PathPoint>) => Promise<void>;
  onPathCommit?: (pathId: string, sourceIndex: number, pointJson: Json<PathPoint>) => Promise<void>;
  onPathInsert?: (pathId: string, sourceIndex: number, pointJson: Json<PathPoint>) => Promise<void>;
  onDoubleClickFinish?: () => Promise<void>;
  onSavedPathsArrived?: (pathIdsJson: Json<string[]>) => Promise<void>;
  onRadialRequest?: (
    entityId: string | null,
    screenX: number,
    screenY: number,
    lat: number,
    lng: number,
  ) => Promise<void>;
  onTrackingLost?: () => Promise<void>;
  onViewChange?: (lat: number, lng: number, zoom: number) => Promise<void>;
  onPointerTypeChange?: (pointerType: string) => Promise<void>;
  onHandleReady?: () => Promise<void>;
  onDeltaDrawn?: (seq: number) => Promise<void>;
  onDeltaFailed?: (seq: number) => Promise<void>;
  onFlyToDone?: (commandId: number) => Promise<void>;
  dom?: DOMProps;
};

export default function MapView({
  ref,
  filterJson,
  flyToTarget,
  baseLayer = "satellite",
  apiBase,
  colorScheme = "dark",
  bgColor = "rgb(22, 22, 22)",
  initialLat,
  initialLng,
  initialZoom,
  coverageVisible = false,
  shapesVisible = true,
  trackHistoryVisible = false,
  clusteringEnabled = true,
  gridVisible = false,
  mapInsets,
  isPlacing = false,
  placementCoordColors,
  onEntityClick,
  onMapClick,
  onPathCommit,
  onPathInsert,
  onDoubleClickFinish,
  onSavedPathsArrived,
  onRadialRequest,
  onTrackingLost,
  onViewChange,
  onPointerTypeChange,
  onHandleReady,
  onDeltaDrawn,
  onDeltaFailed,
  onFlyToDone,
}: MapViewProps) {
  const initialView =
    initialLat != null && initialLng != null && initialZoom != null
      ? { lat: initialLat, lng: initialLng, zoom: initialZoom }
      : undefined;
  const mapActionsRef = useRef<MapActions | null>(null);
  const [actionsReady, setActionsReady] = useState(false);
  const lastFlyToCommandIdRef = useRef(-1);
  const pendingFlyToRef = useRef<{
    lat: number;
    lng: number;
    alt?: number;
    duration?: number;
    zoom?: number;
  } | null>(null);

  // the map engine holds the entities, and no delta can arrive until it is ready
  const engineRef = useRef<MapEngine | null>(null);
  // what the map draws now, read at event time
  const drawnRef = useRef<EntityLookup>(NO_ENTITIES);

  const onDeltaDrawnRef = useRef(onDeltaDrawn);
  const onDeltaFailedRef = useRef(onDeltaFailed);
  useEffect(() => {
    onDeltaDrawnRef.current = onDeltaDrawn;
    onDeltaFailedRef.current = onDeltaFailed;
  });

  const [pushedBaseLayer, setPushedBaseLayer] = useState<string>(baseLayer);
  const [pushedFilterJson, setPushedFilterJson] = useState(filterJson);
  const [pushedCoverageVisible, setPushedCoverageVisible] = useState(coverageVisible);
  const [pushedShapesVisible, setPushedShapesVisible] = useState(shapesVisible);
  const [pushedTrackHistoryVisible, setPushedTrackHistoryVisible] = useState(trackHistoryVisible);
  const [pushedClusteringEnabled, setPushedClusteringEnabled] = useState(clusteringEnabled);
  const [pushedGridVisible, setPushedGridVisible] = useState(gridVisible);
  const [pushedBullseyeCenter, setPushedBullseyeCenter] = useState<GeoPosition | null>(null);
  const [pushedPaths, setPushedPaths] = useState<readonly MapPath[]>([]);
  const [pushedDrawingId, setPushedDrawingId] = useState<string | null>(null);
  const [pushedEditablePathId, setPushedEditablePathId] = useState<string | null>(null);
  const editablePathIdRef = useRef<string | null>(null);
  const [pathDragOverride, setPathDragOverride] = useState<{
    pathId: string;
    sourceIndex: number;
    point: PathPoint;
  } | null>(null);
  const [pushedActiveTool, setPushedActiveTool] = useState<ActiveTool>("none");
  const [pushedHiddenLayerIds, setPushedHiddenLayerIds] = useState<Set<string>>(new Set());
  const [pushedLayerOpacity, setPushedLayerOpacity] = useState<Record<string, number>>({});

  const filter = pushedFilterJson ? decodeJson(pushedFilterJson) : undefined;
  const resolvedFilter = filter ?? {
    tracks: { blue: true, red: true, neutral: true, unknown: true, unclassified: true },
    sensors: {},
  };

  // The map calls this with the entities it draws, so a path end moves in the same frame as its marker.
  const buildPathData = (entities: EntityLookup) => {
    const renderedPaths = collectRenderedPaths({
      entities,
      local: pushedPaths,
      editingId: pushedEditablePathId,
      dragOverride: pathDragOverride,
    });

    const pathAnchorPositions = new Map<string, GeoPosition>();
    const pathAnchorVerticalRates = new Map<string, number>();

    for (const path of renderedPaths) {
      for (const point of path.points) {
        if (point.type !== "entity") continue;

        const entity = entities.get(point.entityId);

        if (entity?.position) pathAnchorPositions.set(point.entityId, entity.position);

        const verticalRate = calculateVerticalRate(entity?.velocityEnu);

        if (verticalRate !== undefined) pathAnchorVerticalRates.set(point.entityId, verticalRate);
      }
    }

    return {
      paths: renderedPaths.map((path) =>
        buildPathLayerData(path, pathAnchorPositions, pathAnchorVerticalRates),
      ),
      drawingId: pushedDrawingId,
    };
  };

  const handleDrawnChange = (entities: EntityLookup) => {
    drawnRef.current = entities;

    const arrived = arrivedPathIds(pushedPaths, (id) => entities.has(id));

    if (arrived.length > 0) void onSavedPathsArrived?.(encodeJson(arrived));

    if (hasDragLanded(entities, pathDragOverride)) setPathDragOverride(null);
  };

  // SAFETY: Expo types each handle method as taking any JSONValue, which no typed method matches. Every
  // argument here is a string, number, boolean, null or left out, which the bridge carries.
  useDOMImperativeHandle(
    ref as Ref<DOMImperativeFactory>,
    () =>
      ({
        zoomIn: () => mapActionsRef.current?.zoomIn(),
        zoomOut: () => mapActionsRef.current?.zoomOut(),
        flyTo: (lat: number, lng: number, _alt?: number, duration?: number, zoom?: number) => {
          if (mapActionsRef.current) {
            mapActionsRef.current.flyTo({ lat, lng }, { duration: duration ?? 1.5, zoom });
          } else {
            pendingFlyToRef.current = { lat, lng, alt: _alt, duration, zoom };
          }
        },
        pushDelta: (deltaJson: Json<WireDelta>, seq: number) => {
          engineRef.current?.applyDelta(deltaJson, seq);
        },
        pushSettings: (
          baseLayer: string,
          filterJson: Json<EntityFilter>,
          coverageVisible: boolean,
          shapesVisible: boolean,
          trackHistoryVisible: boolean,
          clusteringEnabled: boolean,
          gridVisible: boolean,
        ) => {
          setPushedBaseLayer(baseLayer);
          setPushedFilterJson(filterJson);
          setPushedCoverageVisible(coverageVisible);
          setPushedShapesVisible(shapesVisible);
          setPushedTrackHistoryVisible(trackHistoryVisible);
          setPushedClusteringEnabled(clusteringEnabled);
          setPushedGridVisible(gridVisible);
        },
        pushBullseye: (centerJson: Json<GeoPosition> | null) => {
          setPushedBullseyeCenter(centerJson ? decodeJson(centerJson) : null);
        },
        pushPaths: (
          pathsJson: Json<readonly MapPath[]>,
          drawingId: string | null,
          activeTool: ActiveTool,
          editablePathId: string | null,
        ) => {
          const paths = decodeJson(pathsJson);
          const previousEditingId = editablePathIdRef.current;
          editablePathIdRef.current = editablePathId;
          setPushedPaths(paths);
          setPushedDrawingId(drawingId);
          setPushedActiveTool(activeTool);
          setPushedEditablePathId(editablePathId);
          setPathDragOverride((override) =>
            reconcileEditDragOverride(paths, editablePathId, override, previousEditingId),
          );
        },
        pushHiddenLayers: (idsJson: Json<string[]>) => {
          setPushedHiddenLayerIds(new Set(decodeJson(idsJson)));
        },
        pushLayerOpacity: (json: Json<Record<string, number>>) => {
          setPushedLayerOpacity(decodeJson(json));
        },
      }) satisfies MapViewRef as unknown as DOMImperativeFactory,
    [],
  );

  // after the handle hook, whose effect registers the handle with the native side first
  useEffect(() => void onHandleReady?.(), []);

  useEffect(() => {
    if (!flyToTarget || !actionsReady || !mapActionsRef.current) return;
    if (flyToTarget.commandId === lastFlyToCommandIdRef.current) return;

    lastFlyToCommandIdRef.current = flyToTarget.commandId;
    mapActionsRef.current.flyTo(
      { lat: flyToTarget.lat, lng: flyToTarget.lng },
      { duration: flyToTarget.duration ?? 1.5, zoom: flyToTarget.zoom },
    );
    void onFlyToDone?.(flyToTarget.commandId);
  }, [flyToTarget, actionsReady]);

  const handleActionsReady = (actions: MapActions) => {
    mapActionsRef.current = actions;
    setActionsReady(true);

    if (pendingFlyToRef.current) {
      const { lat, lng, duration, zoom } = pendingFlyToRef.current;
      actions.flyTo({ lat, lng }, { duration: duration ?? 1.5, zoom });
      pendingFlyToRef.current = null;
    }
  };

  const handlePathDrag = (
    pathId: string,
    sourceIndex: number,
    point: PathPoint,
    phase: "move" | "release",
  ) => {
    setPathDragOverride({ pathId, sourceIndex, point });
    if (phase === "move") return;

    setPushedPaths((paths) =>
      paths.map((path) =>
        path.id === pathId
          ? movePathVertex(
              path,
              sourceIndex,
              point,
              livePositions(drawnRef.current, [...path.points, point]),
            )
          : path,
      ),
    );

    if (!drawnRef.current.has(pathId)) setPathDragOverride(null);

    return onPathCommit?.(pathId, sourceIndex, encodeJson(point))?.catch(() => {
      setPathDragOverride(null);
    });
  };

  const baseStyles = `
    html, body, #root {
      width: 100%;
      height: 100%;
      margin: 0;
      padding: 0;
      background-color: ${bgColor};
    }
  `;

  return (
    <div
      style={{
        width: "100%",
        height: "100%",
        background: bgColor,
        position: "relative",
        zIndex: 0,
      }}
    >
      <style>{baseStyles}</style>
      <MapAdapter
        onEngineReady={(engine) => {
          engineRef.current = engine;
        }}
        onDeltaDrawn={(seq) => void onDeltaDrawnRef.current?.(seq)}
        onDeltaFailed={(seq) => void onDeltaFailedRef.current?.(seq)}
        onDrawnChange={handleDrawnChange}
        buildPathData={buildPathData}
        filter={resolvedFilter}
        baseLayer={pushedBaseLayer}
        apiBase={apiBase}
        colorScheme={colorScheme}
        initialView={initialView}
        coverageVisible={pushedCoverageVisible}
        shapesVisible={pushedShapesVisible}
        trackHistoryVisible={pushedTrackHistoryVisible}
        clusteringEnabled={pushedClusteringEnabled}
        gridVisible={pushedGridVisible}
        mapInsets={mapInsets}
        isPlacing={isPlacing}
        placementCoordColors={placementCoordColors}
        bullseyeCenter={pushedBullseyeCenter}
        activeTool={pushedActiveTool}
        editablePathId={pushedEditablePathId}
        getRangePreviewLabel={getRangePreviewLabel}
        hiddenMapLayerIds={pushedHiddenLayerIds}
        mapLayerOpacityOverrides={pushedLayerOpacity}
        onEntityClick={async (id) => await onEntityClick?.(id)}
        onMapClick={async (point) => await onMapClick?.(encodeJson(point))}
        onPathDrag={handlePathDrag}
        onPathInsert={async (pathId, sourceIndex, point) =>
          await onPathInsert?.(pathId, sourceIndex, encodeJson(point))
        }
        onDoubleClickFinish={() => void onDoubleClickFinish?.()}
        onRadialRequest={async (entityId, screenX, screenY, lat, lng) =>
          await onRadialRequest?.(entityId, screenX, screenY, lat, lng)
        }
        onTrackingLost={async () => await onTrackingLost?.()}
        onViewChange={async (lat, lng, zoom) => await onViewChange?.(lat, lng, zoom)}
        onPointerTypeChange={async (pointerType) => await onPointerTypeChange?.(pointerType)}
        onActionsReady={handleActionsReady}
      />
    </div>
  );
}
