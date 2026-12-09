import "maplibre-gl/dist/maplibre-gl.css";
import "./overrides.css";

import type { Layer, PickingInfo } from "@deck.gl/core";
import { MapboxOverlay } from "@deck.gl/mapbox";
import type { MapMouseEvent, MapTouchEvent, StyleSpecification } from "maplibre-gl";
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { MapRef, ViewStateChangeEvent } from "react-map-gl/maplibre";
import { Map as MapGL, ScaleControl, useControl } from "react-map-gl/maplibre";

import { BASE_LAYER_SOURCES, DEFAULT_POSITION, isBaseLayer } from "../../constants";
import { createAssemblyRules } from "../../engine/assembly-rules";
import { createClusterWorkerClient } from "../../engine/cluster-worker-client";
import type { LayerUi } from "../../engine/drawn-layers";
import { entityById, sideLookup } from "../../engine/entity-table";
import { createFollowCamera } from "../../engine/follow-camera";
import { createLayerRenderer } from "../../engine/layer-renderer";
import { createMapEngine, type DeltaSeq, type MapEngine } from "../../engine/map-engine";
import { sameIds } from "../../engine/marker-grouping";
import { drawingPreviewFeatures } from "../../geometry/drawing-preview";
import { createShapeLayer } from "../../layers";
import { LABEL_FONT } from "../../layers/label-layer";
import { MgrsGridLabelLayer } from "../../layers/mgrs-grid-label-layer";
import {
  createRangeInteractionLayers,
  PATH_FILL_LAYER_ID,
  PATH_LINE_CASING_LAYER_ID,
  PATH_SEGMENT_LABEL_LAYER_ID,
  PATH_TOTAL_LABEL_LAYER_ID,
  PATH_VERTEX_LAYER_ID,
  type PathLayerData,
  pathLineColor,
  type RangePreview,
} from "../../layers/path-layer";
import { findDrawnPathVertex, type PathVertex } from "../../layers/path-logic";
import type {
  BaseLayer,
  EntityFilter,
  EntityLookup,
  GeoPosition,
  MapInset,
  PathPoint,
} from "../../types";
import { type GeodesicViewport, wrapLongitude } from "../../utils/geodesic-path";
// source: https://github.com/openmaptiles/positron-gl-style/blob/master/style.json
import openmaptilesStyle from "./assets/openmaptiles-style.json";
import { CenterReticle } from "./center-reticle";
import { setupMapGestureDrag } from "./map-gesture-drag";
import { nextOpenOnMap, NOTHING_OPEN, type OpenOnMapEvent } from "./open-on-map";
import {
  type ActiveTool,
  closingVertexOf,
  findPickedEntityId,
  findPickedPathId,
  findPickedPathVertexTarget,
  findPickedShapeId,
  findPlacingPath,
  isSlippedClick,
  isVertexUnlocked,
  PATH_VERTEX_PICK_RADIUS,
  pathAnchors,
  type PathVertexTarget,
  resolveClaimedVertexTap,
  resolveEntityLayerClick,
  resolveMapClick,
  resolveMapCursor,
  resolveRangeMapCommit,
  shouldFinishOnDoubleClick,
  vertexPickRadius,
} from "./path-map-interaction";
import { createPluginMapLayers, touchesMapLayers } from "./plugin-map-layers";
import { useMgrsGrid } from "./use-mgrs-grid";

export type { ActiveTool, DeltaSeq, MapEngine };

// Read before any pointer event reaches the map, so it cannot wait for one.
function detectPointerType(): string | null {
  if (typeof window === "undefined" || !window.matchMedia) return null;
  return window.matchMedia("(pointer: coarse)").matches ? "touch" : null;
}

type ViewState = {
  longitude: number;
  latitude: number;
  zoom: number;
  samplingViewport?: GeodesicViewport;
};

const INITIAL_VIEW_STATE: ViewState = {
  longitude: DEFAULT_POSITION.lng,
  latitude: DEFAULT_POSITION.lat,
  zoom: DEFAULT_POSITION.zoom,
};

type DeckGLOverlayProps = {
  pickingRadius?: number;
  onClick?: (info: PickingInfo) => void;
  onHover?: (info: PickingInfo) => void;
  onAfterRender: () => void;
  onOverlayReady: (overlay: MapboxOverlay | null) => void;
};

// its layers are set outside React renders
function DeckGLOverlay({
  pickingRadius,
  onClick,
  onHover,
  onAfterRender,
  onOverlayReady,
}: DeckGLOverlayProps) {
  const overlay = useControl(
    () =>
      new MapboxOverlay({
        pickingRadius,
        onClick,
        onHover,
        onAfterRender,
        useDevicePixels: 2,
        // luma.gl turns on WebGL debug mode outside production, which wraps every GL call
        // and slows pan and zoom.
        deviceProps: { debug: false },
      }),
  );

  useEffect(() => {
    onOverlayReady(overlay);

    return () => onOverlayReady(null);
  }, [overlay, onOverlayReady]);

  try {
    overlay.setProps({ pickingRadius, onClick, onHover, onAfterRender });
  } catch {
    // The map is mid-rebuild after a GL context loss. The next render sets the props.
  }

  return null;
}

const createRasterStyle = (
  tiles: string[],
  attribution: string,
  maxZoom = 20,
): StyleSpecification => ({
  version: 8,
  glyphs: "https://demotiles.maplibre.org/font/{fontstack}/{range}.pbf",
  sources: {
    raster: {
      type: "raster",
      tiles,
      tileSize: 256,
      maxzoom: maxZoom,
      attribution,
    },
  },
  layers: [
    { id: "background", type: "background", paint: { "background-color": "#000000" } },
    { id: "raster-layer", type: "raster", source: "raster", paint: {} },
  ],
});

// An offline basemap is a full style, so the map swaps it in at once.
function buildOfflineStyle(tileUrl: string, apiBase: string): StyleSpecification {
  const url = `${apiBase}${tileUrl}`;

  if (tileUrl.endsWith(".pbf")) {
    // SAFETY: the bundled file is a valid style. A JSON import types its enum fields as plain
    // strings.
    const base = openmaptilesStyle as unknown as StyleSpecification;

    return {
      ...base,
      glyphs: `${apiBase}/glyphs/{fontstack}/{range}.pbf`,
      sources: { openmaptiles: { type: "vector", tiles: [url] } },
      layers: base.layers.map((l) =>
        l.type === "symbol"
          ? { ...l, layout: { ...l.layout, "text-font": ["Noto Sans Regular"] } }
          : l,
      ),
    };
  }
  return createRasterStyle([url], "", 22);
}

const STYLES: Record<BaseLayer, StyleSpecification | string> = {
  dark: BASE_LAYER_SOURCES.dark.url,
  satellite: createRasterStyle(
    [BASE_LAYER_SOURCES.satellite.url],
    BASE_LAYER_SOURCES.satellite.attribution,
    BASE_LAYER_SOURCES.satellite.maxZoom,
  ),
  street: BASE_LAYER_SOURCES.street.url,
};

function mapStyleFor(baseLayer: string, apiBase: string): StyleSpecification | string {
  if (baseLayer.startsWith("/tiles/")) return buildOfflineStyle(baseLayer, apiBase);

  return STYLES[isBaseLayer(baseLayer) ? baseLayer : "dark"];
}

const DEFAULT_FILTER: EntityFilter = {
  tracks: { blue: true, red: true, neutral: true, unknown: true, unclassified: true },
  sensors: {},
};

type PlacementCoordColors = { bg: string; border: string; text: string };

export type MapActions = {
  flyTo: (position: GeoPosition, options?: { zoom?: number; duration?: number }) => void;
  zoomIn: () => void;
  zoomOut: () => void;
  getView: () => { lat: number; lng: number; zoom: number } | null;
};

export type MapClickPoint = PathPoint;

export type MapViewProps = {
  onEngineReady: (engine: MapEngine) => void;
  // after the delta with this number is drawn
  onDeltaDrawn: (seq: DeltaSeq) => void;
  // after the map dropped a delta it could not read
  onDeltaFailed: (seq: DeltaSeq) => void;
  onDrawnChange?: (entities: EntityLookup) => void;
  buildPathData: (entities: EntityLookup) => PathLayerData | null;
  filter?: EntityFilter;
  // An online layer name, or the tile URL of an offline basemap.
  baseLayer?: string;
  // The engine's origin. On Android it differs from the map page's own origin (file://).
  apiBase: string;
  colorScheme?: "dark" | "light";
  initialView?: { lat: number; lng: number; zoom: number };
  coverageVisible?: boolean;
  shapesVisible?: boolean;
  trackHistoryVisible?: boolean;
  clusteringEnabled?: boolean;
  gridVisible?: boolean;
  mapInsets?: MapInset[];
  bullseyeCenter?: GeoPosition | null;
  activeTool?: ActiveTool;
  editablePathId?: string | null;
  hiddenMapLayerIds?: ReadonlySet<string>;
  mapLayerOpacityOverrides?: Readonly<Record<string, number>>;
  isPlacing?: boolean;
  placementCoordColors?: PlacementCoordColors;
  getRangePreviewLabel?: (source: GeoPosition, target: GeoPosition) => string;
  onEntityClick?: (id: string | null) => void | Promise<void>;
  onMapClick?: (point: MapClickPoint) => void | Promise<void>;
  onPathDrag?: (
    pathId: string,
    sourceIndex: number,
    point: MapClickPoint,
    phase: "move" | "release",
  ) => void | Promise<void>;
  onPathInsert?: (
    pathId: string,
    sourceIndex: number,
    point: MapClickPoint,
  ) => void | Promise<void>;
  onDoubleClickFinish?: () => void;
  onRadialRequest?: (
    entityId: string | null,
    screenX: number,
    screenY: number,
    lat: number,
    lng: number,
  ) => void | Promise<void>;
  onActionsReady?: (actions: MapActions) => void;
  onTrackingLost?: () => void | Promise<void>;
  onViewChange?: (lat: number, lng: number, zoom: number) => void | Promise<void>;
  onPointerTypeChange?: (pointerType: string) => void | Promise<void>;
};

export function MapView({
  onEngineReady,
  onDeltaDrawn,
  onDeltaFailed,
  onDrawnChange,
  buildPathData,
  filter = DEFAULT_FILTER,
  baseLayer = "satellite",
  apiBase,
  colorScheme = "dark",
  initialView,
  coverageVisible = false,
  shapesVisible = true,
  trackHistoryVisible = false,
  clusteringEnabled = true,
  gridVisible = false,
  mapInsets,
  bullseyeCenter = null,
  activeTool = "none",
  editablePathId = null,
  hiddenMapLayerIds,
  mapLayerOpacityOverrides,
  isPlacing = false,
  placementCoordColors,
  getRangePreviewLabel,
  onEntityClick,
  onMapClick,
  onPathDrag,
  onPathInsert,
  onDoubleClickFinish,
  onRadialRequest,
  onActionsReady,
  onTrackingLost,
  onViewChange,
  onPointerTypeChange,
}: MapViewProps) {
  const mapRef = useRef<MapRef>(null);
  const samplingViewportRef = useRef<{ zoom: number; viewport: GeodesicViewport } | null>(null);

  const getSamplingViewport = (): GeodesicViewport | undefined => {
    const map = mapRef.current;
    if (!map) return undefined;
    const bounds = map.getBounds();
    const zoom = Math.ceil(map.getZoom());
    const west = bounds.getWest();
    const east = bounds.getEast();
    const south = bounds.getSouth();
    const north = bounds.getNorth();
    const width = east - west;
    const height = north - south;
    const cached = samplingViewportRef.current;
    if (
      cached?.zoom === zoom &&
      west - width / 2 >= cached.viewport.west &&
      east + width / 2 <= cached.viewport.east &&
      south - height / 2 >= cached.viewport.south &&
      north + height / 2 <= cached.viewport.north
    )
      return cached.viewport;
    // Refine ahead of a pan, while the old geometry still covers the visible viewport.
    const viewport = {
      west: west - 2 * width,
      east: east + 2 * width,
      south: south - 2 * height,
      north: north + 2 * height,
    };
    samplingViewportRef.current = { zoom, viewport };
    return viewport;
  };
  const onlineBaseLayer: BaseLayer | null = isBaseLayer(baseLayer) ? baseLayer : null;
  const resolvedInitialView = initialView
    ? { longitude: initialView.lng, latitude: initialView.lat, zoom: initialView.zoom }
    : INITIAL_VIEW_STATE;
  const [viewState, setViewState] = useState<ViewState>(resolvedInitialView);

  const { viewportBounds, gridGeometry, gridLayers, refreshViewportBounds } = useMgrsGrid({
    mapRef,
    visible: gridVisible,
    zoom: viewState.zoom,
    baseLayer: onlineBaseLayer ?? "dark",
  });

  // A new style object makes the map diff and reload its style, so the style is built only when the base layer
  // changes, and an offline basemap's full style is not rebuilt on every render.
  const [mapStyle, setMapStyle] = useState(() => ({
    baseLayer,
    apiBase,
    style: mapStyleFor(baseLayer, apiBase),
  }));

  if (mapStyle.baseLayer !== baseLayer || mapStyle.apiBase !== apiBase) {
    setMapStyle({ baseLayer, apiBase, style: mapStyleFor(baseLayer, apiBase) });
  }

  // moves that change no zoom leave the centre in state behind, so placing reads it from the map as it starts
  useLayoutEffect(() => {
    const center = isPlacing ? mapRef.current?.getMap().getCenter() : undefined;

    if (!center) return;

    setViewState((previous) => ({ ...previous, latitude: center.lat, longitude: center.lng }));
  }, [isPlacing]);

  const [fontLoaded, setFontLoaded] = useState(false);
  const [pointerType, setPointerType] = useState<string | null>(detectPointerType);
  const pointerTypeRef = useRef<string | null>(pointerType);
  const viewStateRef = useRef(viewState);

  // Everything deck.gl and maplibre call back into reads through a ref, because
  // the handlers are installed once and would otherwise hold the props of that
  // render forever.
  const onEntityClickRef = useRef(onEntityClick);
  const onMapClickRef = useRef(onMapClick);
  const onPathDragRef = useRef(onPathDrag);
  const onPathInsertRef = useRef(onPathInsert);
  const pathDataRef = useRef<PathLayerData | null>(null);
  const activeToolRef = useRef(activeTool);
  const onRadialRequestRef = useRef(onRadialRequest);
  const onDoubleClickFinishRef = useRef(onDoubleClickFinish);
  const getRangePreviewLabelRef = useRef(getRangePreviewLabel);
  const onDeltaDrawnRef = useRef(onDeltaDrawn);
  const onDeltaFailedRef = useRef(onDeltaFailed);
  const onDrawnChangeRef = useRef(onDrawnChange);
  const onTrackingLostRef = useRef(onTrackingLost);
  const pathBaseLayerRef = useRef<BaseLayer>(onlineBaseLayer ?? "dark");
  const overlayRef = useRef<MapboxOverlay | null>(null);
  const pathInteractionLayersRef = useRef<Layer[]>([]);

  const [{ engine, renderer }] = useState(() => {
    const layerRenderer = createLayerRenderer({ onAtlasReady: () => mapEngine.redraw() });

    const mapEngine = createMapEngine({
      renderer: layerRenderer,
      onDrawn: (seq) => onDeltaDrawnRef.current(seq),
      onDeltaFailed: (seq) => onDeltaFailedRef.current(seq),
      createClusterWorker: createClusterWorkerClient,
    });

    return { engine: mapEngine, renderer: layerRenderer };
  });

  const drawnEntities = () => sideLookup(engine.drawn().side);
  const pathPreviewRef = useRef<{
    preview: RangePreview;
    closingVertex: PathVertex | null;
  } | null>(null);
  const pulseFrameRef = useRef<number | null>(null);
  const pulseStartedAtRef = useRef(0);
  const pathAimPointRef = useRef<{ x: number; y: number } | null>(null);
  const refreshRangeAimRef = useRef<() => void>(() => {});
  const suppressRangeTapRef = useRef(false);
  const actionsReadyCalledRef = useRef(false);
  const pluginLayersRef = useRef<ReturnType<typeof createPluginMapLayers> | null>(null);
  const isDraggingRef = useRef(false);
  const dragTimeoutRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const lastLayerClickTimeRef = useRef(0);
  const isAnimatingRef = useRef(false);
  const pressRef = useRef<{ t: number; x: number; y: number } | null>(null);
  const [openOnMap, setOpenOnMap] = useState(NOTHING_OPEN);
  const [localInsets, setLocalInsets] = useState<MapInset[]>([]);

  const gridLabelLayers = useMemo(
    () =>
      gridGeometry && viewportBounds
        ? [
            new MgrsGridLabelLayer({
              id: "mgrs-grid-labels",
              geometry: gridGeometry,
              bounds: viewportBounds,
              mapInsets: [...(mapInsets ?? []), ...localInsets],
              baseLayer: onlineBaseLayer ?? "dark",
            }),
          ]
        : [],
    [gridGeometry, viewportBounds, mapInsets, localInsets, onlineBaseLayer],
  );

  const sizeObserverRef = useRef<ResizeObserver | null>(null);
  const sizeReconcileTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);
  const pathDragCleanupRef = useRef<(() => void) | null>(null);

  useEffect(() => {
    document.fonts
      .load(LABEL_FONT)
      .catch((error: unknown) => console.error("[MapView] Inter failed to load:", error))
      .finally(() => setFontLoaded(true));
  }, []);

  useEffect(() => {
    if (pointerTypeRef.current) void onPointerTypeChange?.(pointerTypeRef.current);
  }, []);

  useEffect(() => {
    onEngineReady(engine);

    return () => {
      sizeObserverRef.current?.disconnect();
      pathDragCleanupRef.current?.();
      pluginLayersRef.current?.dispose();
      stopClosingPulse();
      if (sizeReconcileTimerRef.current) clearTimeout(sizeReconcileTimerRef.current);
      engine.dispose();
      renderer.dispose();
    };
  }, []);

  // Synced after commit rather than during render. React may throw away a ref written
  // mid-render, and handlers that can fire before a passive effect runs read these.
  useLayoutEffect(() => {
    viewStateRef.current = viewState;
    onEntityClickRef.current = onEntityClick;
    onMapClickRef.current = onMapClick;
    onPathDragRef.current = onPathDrag;
    onPathInsertRef.current = onPathInsert;
    activeToolRef.current = activeTool;
    onRadialRequestRef.current = onRadialRequest;
    onDoubleClickFinishRef.current = onDoubleClickFinish;
    onDeltaDrawnRef.current = onDeltaDrawn;
    onDeltaFailedRef.current = onDeltaFailed;
    onDrawnChangeRef.current = onDrawnChange;
    onTrackingLostRef.current = onTrackingLost;
    editablePathIdRef.current = editablePathId;
    getRangePreviewLabelRef.current = getRangePreviewLabel;
    pathBaseLayerRef.current = onlineBaseLayer ?? "dark";
  });

  useEffect(() => {
    const handleKey = (e: KeyboardEvent) => {
      if (e.key !== "Enter") return;
      // The app handles Enter while something is being placed or edited.
      if (activeTool !== "none" || editablePathId) return;

      const { side } = engine.drawn();
      const { selectedId } = side.view;

      if (!selectedId) return;

      const entity = entityById(side, selectedId);

      if (!entity?.position) return;

      const map = mapRef.current?.getMap();

      if (!map) return;

      const p = map.project([entity.position.lng, entity.position.lat]);
      void onRadialRequestRef.current?.(
        selectedId,
        p.x,
        p.y,
        entity.position.lat,
        entity.position.lng,
      );
    };

    window.addEventListener("keydown", handleKey);

    return () => window.removeEventListener("keydown", handleKey);
  }, [activeTool, editablePathId]);

  const setCursor = (cursor: string) => {
    const canvas = mapRef.current?.getCanvas();
    if (canvas && canvas.style.cursor !== cursor) {
      canvas.style.cursor = cursor;
    }
  };

  const pickEntityId = (x: number, y: number) => {
    const info = overlayRef.current?.pickObject({
      x,
      y,
      radius: 8,
      layerIds: ["entities", "entities-overflow"],
    });

    return findPickedEntityId(info ? [info.object] : []);
  };

  const pickPathEntityId = (x: number, y: number) => {
    if (activeToolRef.current === "range") return null;
    const info = overlayRef.current?.pickObject({
      x,
      y,
      radius: PATH_VERTEX_PICK_RADIUS,
      layerIds: [PATH_LINE_CASING_LAYER_ID, PATH_SEGMENT_LABEL_LAYER_ID, PATH_TOTAL_LABEL_LAYER_ID],
    });
    const pathId = findPickedPathId(info?.object);

    return pathId && drawnEntities().has(pathId) ? pathId : null;
  };

  const editablePathIdRef = useRef(editablePathId);

  const pickPathVertexTarget = (x: number, y: number) => {
    const info = overlayRef.current?.pickObject({
      x,
      y,
      radius: PATH_VERTEX_PICK_RADIUS,
      layerIds: [PATH_VERTEX_LAYER_ID],
    });
    const target = findPickedPathVertexTarget(info?.object);
    return isVertexUnlocked(
      target,
      editablePathIdRef.current,
      pathDataRef.current?.drawingId ?? null,
    )
      ? target
      : null;
  };

  const pickShapeEntityId = (x: number, y: number) => {
    const info = overlayRef.current?.pickObject({
      x,
      y,
      radius: 8,
      layerIds: ["shapes", PATH_FILL_LAYER_ID],
    });
    const id = findPickedShapeId(info?.object);

    return id && drawnEntities().has(id) ? id : null;
  };

  const pickEditableFreeformSegment = (x: number, y: number) => {
    const editableId = editablePathIdRef.current;
    const editable = pathDataRef.current?.paths.find((path) => path.id === editableId);
    if (!editableId || editable?.kind !== "freeform") return null;
    const info = overlayRef.current?.pickObject({
      x,
      y,
      radius: 8,
      layerIds: [PATH_LINE_CASING_LAYER_ID],
    });
    const target = findPickedPathVertexTarget(info?.object);
    return target?.pathId === editableId ? target : null;
  };

  // Right click on web, long press on touch. The long press is timed by hand for Android.
  const setupRadialTriggers = (map: ReturnType<NonNullable<typeof mapRef.current>["getMap"]>) => {
    const fire = (e: MapMouseEvent | MapTouchEvent) => {
      const id =
        pickEntityId(e.point.x, e.point.y) ??
        pickPathEntityId(e.point.x, e.point.y) ??
        pickShapeEntityId(e.point.x, e.point.y);

      void onRadialRequestRef.current?.(id, e.point.x, e.point.y, e.lngLat.lat, e.lngLat.lng);
    };

    let holdTimer: ReturnType<typeof setTimeout> | undefined;
    const cancelHold = () => clearTimeout(holdTimer);

    map.on("contextmenu", (e) => {
      e.preventDefault();
      // Windows fires contextmenu on mouse-up, after the radial's dismiss listener is live.
      // Without this, the same right click bubbles to it and closes the menu it just opened.
      e.originalEvent.stopPropagation();
      fire(e);
    });
    map.on("touchstart", (e) => {
      cancelHold();
      suppressRangeTapRef.current = false;
      holdTimer = setTimeout(() => {
        suppressRangeTapRef.current = true;
        const segment = pickEditableFreeformSegment(e.point.x, e.point.y);
        const insert = onPathInsertRef.current;
        if (segment && insert) {
          void insert(segment.pathId, segment.sourceIndex, {
            type: "coordinate",
            position: { lat: e.lngLat.lat, lng: wrapLongitude(e.lngLat.lng) },
          });
          return;
        }
        fire(e);
      }, 450);
    });
    map.on("touchmove", cancelHold);
    map.on("touchend", cancelHold);

    // A tool with no point count of its own, and an open edit, both need a way
    // to say "done" without reaching for the bar. Anything else keeps the
    // double-click zoom.
    map.on("dblclick", (e) => {
      if (
        !shouldFinishOnDoubleClick(
          pointerTypeRef.current,
          placingPath()?.endsByGesture === true,
          editablePathIdRef.current !== null,
        )
      )
        return;
      e.preventDefault();
      onDoubleClickFinishRef.current?.();
    });
  };

  const commitRangeEntity = (entityId: string) => {
    const drawingPath = pathDataRef.current?.paths.find(
      (path) => path.id === pathDataRef.current?.drawingId,
    );
    const lastPosition = drawingPath?.vertices.at(-1)?.position;
    const entityPosition = drawnEntities().get(entityId)?.position;
    if (
      lastPosition &&
      entityPosition &&
      lastPosition.lat === entityPosition.lat &&
      lastPosition.lng === entityPosition.lng
    ) {
      return;
    }
    clearRangeAim();
    void onMapClickRef.current?.({ type: "entity", entityId });
  };

  const resolveRangeAtScreenPoint = (
    point: { x: number; y: number },
    coordinate?: GeoPosition,
    pickedPathVertex?: PathVertexTarget | null,
  ) => {
    const map = mapRef.current;
    const data = pathDataRef.current;
    return resolveRangeMapCommit({
      point,
      pickedPathVertex:
        pickedPathVertex === undefined ? pickPathVertexTarget(point.x, point.y) : pickedPathVertex,
      drawnPathVertex: findDrawnPathVertex(data, map, point, data?.drawingId) ?? null,
      pickEntityId,
      coordinateForPoint: () => {
        const position = coordinate ?? map?.unproject([point.x, point.y]);
        return position ? { lat: position.lat, lng: wrapLongitude(position.lng) } : undefined;
      },
    });
  };

  const drawingPreviewRef = useRef<Layer[]>([]);
  const lastHoverPointRef = useRef<{ x: number; y: number } | null>(null);

  // The renderer keeps vertex dots above these previews, so a preview never draws through the
  // point it is anchored to.
  const applyOverlayLayers = () => {
    renderer.setInteractionLayers([
      ...drawingPreviewRef.current,
      ...pathInteractionLayersRef.current,
    ]);
  };

  const [handleOverlayReady] = useState(() => (overlay: MapboxOverlay | null) => {
    overlayRef.current = overlay;
    renderer.setOverlay(overlay);
  });

  // A tap on a closable path's first vertex lands exactly on it, which is how
  // a freeform closes into an area.
  const drawingTapPosition = (
    point: { x: number; y: number },
    coordinate: GeoPosition,
  ): GeoPosition => closingVertexAt(point)?.position ?? coordinate;

  const placingPath = () => findPlacingPath(pathDataRef.current);

  const closingVertexAt = (point: { x: number; y: number }): PathVertex | null => {
    // Only closing gets a finger-sized pick radius. Ordinary vertex picks stay narrow.
    const info = overlayRef.current?.pickObject({
      x: point.x,
      y: point.y,
      radius: vertexPickRadius(pointerTypeRef.current === "touch"),
      layerIds: [PATH_VERTEX_LAYER_ID],
    });
    return closingVertexOf(placingPath(), findPickedPathVertexTarget(info?.object));
  };

  const updateDrawingPreview = (point: { x: number; y: number } | null) => {
    const hovered = point ? mapRef.current?.getMap().unproject([point.x, point.y]) : undefined;
    const features = drawingPreviewFeatures({
      data: pathDataRef.current,
      aim: hovered ? { lat: hovered.lat, lng: wrapLongitude(hovered.lng) } : undefined,
      zoom: mapRef.current?.getZoom() ?? viewStateRef.current.zoom,
      viewport: getSamplingViewport(),
    });
    if (features.length === 0 && drawingPreviewRef.current.length === 0) return;

    drawingPreviewRef.current = features.length
      ? createShapeLayer({
          id: "drawing-preview",
          data: features,
          visible: true,
          selectedId: null,
          pickable: false,
          filled: false,
          baseLayer: pathBaseLayerRef.current,
          drawnColor: pathLineColor(pathBaseLayerRef.current),
        })
      : [];
    applyOverlayLayers();
  };

  // Pointer and pan updates stay imperative so aiming never re-renders the map adapter.
  const applyRangeInteractionLayers = (interactionLayers: Layer[]) => {
    pathInteractionLayersRef.current = interactionLayers;
    applyOverlayLayers();
  };

  const renderRangePreview = (pulsePhase = 0) => {
    const current = pathPreviewRef.current;
    applyRangeInteractionLayers(
      current
        ? createRangeInteractionLayers({
            ...current,
            zoom: mapRef.current?.getZoom() ?? viewStateRef.current.zoom,
            viewport: getSamplingViewport(),
            pulsePhase,
            baseLayer: pathBaseLayerRef.current,
          })
        : [],
    );
  };

  const stopClosingPulse = () => {
    if (pulseFrameRef.current === null) return;
    cancelAnimationFrame(pulseFrameRef.current);
    pulseFrameRef.current = null;
  };

  const runClosingPulse = (now: number) => {
    pulseFrameRef.current = null;
    if (!pathAimPointRef.current || !pathPreviewRef.current?.closingVertex) return;
    const elapsed = now - pulseStartedAtRef.current;
    renderRangePreview((1 - Math.cos((elapsed / 1400) * Math.PI * 2)) / 2);
    pulseFrameRef.current = requestAnimationFrame(runClosingPulse);
  };

  const startClosingPulse = () => {
    if (pulseFrameRef.current !== null) return;
    if (window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
      renderRangePreview(0.5);
      return;
    }
    pulseStartedAtRef.current = performance.now();
    renderRangePreview(0);
    pulseFrameRef.current = requestAnimationFrame(runClosingPulse);
  };

  // An anchoring path hit-tests, so aim lands on the entity rather than the
  // cursor. Everything else unprojects, snapped to its first vertex when that
  // would close the path.
  const aimTarget = (
    point: { x: number; y: number },
    anchors: boolean,
    pickedPathVertex?: PathVertexTarget | null,
  ): GeoPosition | undefined => {
    if (anchors) {
      const resolution = resolveRangeAtScreenPoint(point, undefined, pickedPathVertex);
      if (!resolution) return undefined;
      return resolution.point.type === "entity"
        ? drawnEntities().get(resolution.point.entityId)?.position
        : resolution.point.position;
    }
    const position = mapRef.current?.getMap().unproject([point.x, point.y]);
    if (!position) return undefined;
    return drawingTapPosition(point, { lat: position.lat, lng: wrapLongitude(position.lng) });
  };

  const renderRangeAim = (
    point: { x: number; y: number },
    pickedPathVertex?: PathVertexTarget | null,
  ) => {
    const drawing = placingPath();
    const source = drawing?.vertices.at(-1)?.position;
    const target = drawing && aimTarget(point, drawing.anchors ?? false, pickedPathVertex);
    if (!source || !target || (source.lat === target.lat && source.lng === target.lng)) {
      pathPreviewRef.current = null;
      stopClosingPulse();
      applyRangeInteractionLayers([]);
      return;
    }

    const label = getRangePreviewLabelRef.current?.(source, target) ?? "";
    const closingVertex = closingVertexAt(point);
    pathPreviewRef.current = { preview: { source, target, label }, closingVertex };
    if (closingVertex) startClosingPulse();
    else {
      stopClosingPulse();
      renderRangePreview();
    }
  };

  const updateRangeAim = (
    point: { x: number; y: number },
    pickedPathVertex?: PathVertexTarget | null,
  ) => {
    pathAimPointRef.current = point;
    if (!placingPath()?.drawsAsPath) {
      stopClosingPulse();
      applyRangeInteractionLayers([]);
      return;
    }
    renderRangeAim(point, pickedPathVertex);
  };

  const clearRangeAim = () => {
    pathAimPointRef.current = null;
    pathPreviewRef.current = null;
    stopClosingPulse();
    applyRangeInteractionLayers([]);
  };

  useEffect(() => {
    refreshRangeAimRef.current = () => {
      const point = pathAimPointRef.current;
      if (point) updateRangeAim(point);
    };
  });

  const commitPlacementAtScreenPoint = (
    point: { x: number; y: number },
    coordinate?: GeoPosition,
  ) => {
    if (placingPath()?.anchors) {
      commitRangeAtScreenPoint(point, coordinate);
      return;
    }
    const position = coordinate ?? mapRef.current?.getMap().unproject([point.x, point.y]);
    if (!position) return;
    // The leg the preview was drawing has just been placed.
    clearRangeAim();
    void onMapClickRef.current?.({
      type: "coordinate",
      position: drawingTapPosition(point, {
        lat: position.lat,
        lng: wrapLongitude(position.lng),
      }),
    });
  };

  const commitRangeAtScreenPoint = (point: { x: number; y: number }, coordinate?: GeoPosition) => {
    const commit = resolveRangeAtScreenPoint(point, coordinate);
    if (!commit) return;
    clearRangeAim();
    if (commit.point.type === "entity") {
      commitRangeEntity(commit.point.entityId);
    } else {
      void onMapClickRef.current?.(commit.point);
    }
  };

  // The map panned with the cursor, so the release point is still the target.
  const commitRangeAfterSlippedClick = (
    event: React.PointerEvent,
    elapsedMs: number,
    slidePx: number,
  ) => {
    if (activeToolRef.current === "none") return;
    if (!isDraggingRef.current) return;
    if (!isSlippedClick(elapsedMs, slidePx)) return;
    const canvas = mapRef.current?.getCanvas();
    if (!canvas) return;
    const bounds = canvas.getBoundingClientRect();
    commitPlacementAtScreenPoint({
      x: event.clientX - bounds.left,
      y: event.clientY - bounds.top,
    });
  };

  const setupRangeDrag = (map: ReturnType<NonNullable<typeof mapRef.current>["getMap"]>) => {
    let draggedPoint: MapClickPoint | null = null;

    return setupMapGestureDrag({
      map,
      hitTest: ({ x, y }) => {
        draggedPoint = null;
        return pickPathVertexTarget(x, y);
      },
      onTap: (_, coordinate) => {
        if (suppressRangeTapRef.current) {
          suppressRangeTapRef.current = false;
          return;
        }
        // A claimed vertex tap cannot reach the map click route, so this handler owns its commit.
        if (resolveClaimedVertexTap(activeToolRef.current) === "commit-range") {
          commitRangeAtScreenPoint(coordinate.point, coordinate.position);
          return;
        }
        // Pressing a vertex captures the pointer, so a tap meant to close the
        // ring never reaches the map's click handler.
        const closing = closingVertexAt(coordinate.point);
        if (closing) {
          clearRangeAim();
          void onMapClickRef.current?.({ type: "coordinate", position: closing.position });
          return;
        }
        const entityId = pickEntityId(coordinate.point.x, coordinate.point.y);
        if (entityId) {
          lastLayerClickTimeRef.current = Date.now();
          void onEntityClickRef.current?.(entityId);
        }
      },
      onMove: (target, { point, position }) => {
        clearRangeAim();
        setCursor("grabbing");
        const entityId = pathAnchors(pathDataRef.current, target.pathId)
          ? pickEntityId(point.x, point.y)
          : null;
        draggedPoint = entityId ? { type: "entity", entityId } : { type: "coordinate", position };
        void onPathDragRef.current?.(target.pathId, target.sourceIndex, draggedPoint, "move");
      },
      onRelease: (target) => {
        setCursor("grab");
        if (!draggedPoint) return;
        const releasedPoint = draggedPoint;
        draggedPoint = null;
        void onPathDragRef.current?.(target.pathId, target.sourceIndex, releasedPoint, "release");
      },
    });
  };

  const handleMapLoad = () => {
    if (actionsReadyCalledRef.current) return;
    actionsReadyCalledRef.current = true;

    const map = mapRef.current?.getMap();
    if (map) {
      map.touchZoomRotate.disableRotation();
      map.keyboard.disableRotation();

      const center = map.getCenter();
      setViewState({
        longitude: center.lng,
        latitude: center.lat,
        zoom: map.getZoom(),
        samplingViewport: getSamplingViewport(),
      });
      setupRadialTriggers(map);
      pathDragCleanupRef.current = setupRangeDrag(map);
      pluginLayersRef.current = createPluginMapLayers(map, apiBase);
      updatePluginLayers();

      // On Windows the container sometimes reads 0 while the map sizes, and the map then sticks
      // at a small fallback size. Resize on a mismatch, debounced so window drags do not thrash it.
      const container = map.getContainer();
      const controls = [...container.querySelectorAll(".maplibregl-ctrl")];
      const reconcileSize = () => {
        const canvas = map.getCanvas();

        if (
          canvas.clientWidth !== container.clientWidth ||
          canvas.clientHeight !== container.clientHeight
        ) {
          map.resize();
        }

        const origin = canvas.getBoundingClientRect();

        const next = controls.map((control) => {
          const rect = control.getBoundingClientRect();

          return {
            x: rect.left - origin.left,
            y: rect.top - origin.top,
            width: rect.width,
            height: rect.height,
          };
        });

        setLocalInsets((previous) =>
          previous.length === next.length &&
          previous.every((rect, i) => {
            const other = next[i]!;

            return (
              rect.x === other.x &&
              rect.y === other.y &&
              rect.width === other.width &&
              rect.height === other.height
            );
          })
            ? previous
            : next,
        );

        refreshViewportBounds(true);
      };

      sizeObserverRef.current = new ResizeObserver(() => {
        if (sizeReconcileTimerRef.current) clearTimeout(sizeReconcileTimerRef.current);
        sizeReconcileTimerRef.current = setTimeout(reconcileSize, 150);
      });
      sizeObserverRef.current.observe(container);

      for (const control of controls) sizeObserverRef.current.observe(control);
      reconcileSize();
    }

    const actions: MapActions = {
      flyTo: (position, options) => {
        lastLayerClickTimeRef.current = Date.now();
        isAnimatingRef.current = true;
        mapRef.current?.flyTo({
          center: [position.lng, position.lat],
          zoom: options?.zoom,
          duration: (options?.duration ?? 1.5) * 1000,
        });
      },
      zoomIn: () => {
        isAnimatingRef.current = true;
        mapRef.current?.zoomIn({ duration: 400 });
      },
      zoomOut: () => {
        isAnimatingRef.current = true;
        mapRef.current?.zoomOut({ duration: 400 });
      },
      getView: () => {
        const vs = viewStateRef.current;
        return { lat: vs.latitude, lng: vs.longitude, zoom: vs.zoom };
      },
    };
    onActionsReady?.(actions);
  };

  const pluginLayerUi = { hiddenIds: hiddenMapLayerIds, opacity: mapLayerOpacityOverrides };
  const pluginLayerUiRef = useRef(pluginLayerUi);

  const updatePluginLayers = () =>
    pluginLayersRef.current?.update(() => drawnEntities().values(), pluginLayerUiRef.current);

  useEffect(() => {
    pluginLayerUiRef.current = pluginLayerUi;
    updatePluginLayers();
  }, [hiddenMapLayerIds, mapLayerOpacityOverrides]);

  const updateOpenOnMap = (event: OpenOnMapEvent) => {
    if (nextOpenOnMap(openOnMap, event) === openOnMap) return;

    setOpenOnMap((open) => nextOpenOnMap(open, event));
  };

  const handleEntityClick = (id: string): boolean => {
    const decision = resolveEntityLayerClick(
      activeToolRef.current,
      placingPath()?.anchors === true,
      "entity",
    );
    if (decision === "refuse") return false;

    lastLayerClickTimeRef.current = Date.now();
    // A tool that anchors takes the entity as its point rather than selecting it.
    if (decision === "anchor") {
      commitRangeEntity(id);
      return true;
    }

    updateOpenOnMap({
      type: "entity-clicked",
      id,
      parentId: drawnEntities().get(id)?.assemblyParentId,
    });
    void onEntityClickRef.current?.(id);
    return true;
  };

  const handleClusterClick = (
    _clusterId: string,
    lat: number,
    lng: number,
    expansionZoom: number,
  ): boolean => {
    const decision = resolveEntityLayerClick(
      activeToolRef.current,
      placingPath()?.anchors === true,
      "cluster",
    );
    if (decision === "refuse") return false;

    if (decision === "place") {
      clearRangeAim();
      void onMapClickRef.current?.({ type: "coordinate", position: { lat, lng } });
      return true;
    }
    lastLayerClickTimeRef.current = Date.now();
    isAnimatingRef.current = true;
    updateOpenOnMap({ type: "cluster-clicked" });
    mapRef.current?.flyTo({
      center: [lng, lat],
      zoom: Math.min(expansionZoom + 1, 20),
      speed: 1.2,
    });
    return true;
  };

  const handleAssemblyExpand = (rootId: string) => {
    const { side } = engine.drawn();
    const root = entityById(side, rootId);

    if (!root?.position) return;

    let minLat = root.position.lat;
    let maxLat = root.position.lat;
    let minLng = root.position.lng;
    let maxLng = root.position.lng;

    for (const childId of side.children.get(rootId) ?? []) {
      const e = entityById(side, childId);

      if (e?.position) {
        minLat = Math.min(minLat, e.position.lat);
        maxLat = Math.max(maxLat, e.position.lat);
        minLng = Math.min(minLng, e.position.lng);
        maxLng = Math.max(maxLng, e.position.lng);
      }
    }

    // Zoom only when the children are spread out, about 11 m or more apart. Colocated children,
    // such as sensors on a person, spread by pixel offset instead.
    const isSpread = maxLat - minLat > 0.0001 || maxLng - minLng > 0.0001;
    let fittedZoom: number | null = null;

    if (isSpread) {
      const map = mapRef.current;

      if (map) {
        const cam = map.cameraForBounds(
          [
            [minLng, minLat],
            [maxLng, maxLat],
          ],
          { padding: 120 },
        );

        if (cam?.zoom != null) {
          fittedZoom = cam.zoom;

          if (cam.zoom > viewState.zoom) {
            lastLayerClickTimeRef.current = Date.now();
            isAnimatingRef.current = true;
            map.flyTo({ center: cam.center, zoom: cam.zoom, duration: 800 });
          }
        }
      }
    }

    // Starting a flight ends a running camera move, and that move's end checks the zoom limits,
    // so this comes after the flight starts.
    updateOpenOnMap({ type: "group-opened", rootId, fittedZoom });
  };

  // A shape under the pointer is scenery while a tool is placing. Refusing the
  // click is what lets it fall through and place the point.
  const handleShapeClick = (id: string): boolean => {
    if (activeToolRef.current !== "none") return false;

    void onEntityClickRef.current?.(id);

    return true;
  };

  const handlePathClick = (pathId: string): boolean => {
    if (activeToolRef.current !== "none" || !drawnEntities().has(pathId)) return false;

    void onEntityClickRef.current?.(pathId);

    return true;
  };

  const layerUi: LayerUi = {
    filter,
    coverageVisible,
    shapesVisible,
    trackHistoryVisible,
    zoom: viewState.zoom,
    samplingViewport: viewState.samplingViewport,
    baseLayer: onlineBaseLayer,
    colorScheme,
    fontLoaded,
    gridLayers,
    gridLabelLayers,
    pickable: activeTool !== "bullseye",
    placementActive: activeTool !== "none",
    editablePathId,
    bullseyeCenter,
    overlapOffsets: openOnMap.stack?.offsets ?? null,
    openAssemblyId: openOnMap.group?.rootId ?? null,
    buildPathData,
    onEntityClick: handleEntityClick,
    onClusterClick: handleClusterClick,
    onOverlapSpread: (offsets) =>
      updateOpenOnMap({ type: "stack-spread", offsets, zoom: viewState.zoom }),
    onAssemblyExpand: handleAssemblyExpand,
    onShapeClick: handleShapeClick,
    onPathClick: handlePathClick,
  };

  // preventDefault on the event does not reach maplibre's own handler, so the zoom
  // comes off entirely while a double-click means "done". Touch never gets that far,
  // so it keeps the native double-tap zoom.
  const syncDoubleClickZoom = () => {
    const zoom = mapRef.current?.getMap().doubleClickZoom;

    if (!zoom) return;

    if (
      shouldFinishOnDoubleClick(
        pointerTypeRef.current,
        placingPath()?.endsByGesture === true,
        editablePathIdRef.current !== null,
      )
    ) {
      zoom.disable();
    } else {
      zoom.enable();
    }
  };

  useEffect(syncDoubleClickZoom, [activeTool, editablePathId, pointerType]);

  // The drawn paths moved with their anchors, so the previews and tools that follow them redraw.
  const afterPathsMoved = () => {
    syncDoubleClickZoom();

    if (activeToolRef.current === "none") return;

    refreshRangeAimRef.current();

    if (activeToolRef.current === "drawing") updateDrawingPreview(drawingAimPoint());
  };

  const latestRef = useRef({
    updateOpenOnMap,
    handleAssemblyExpand,
    afterPathsMoved,
    openAssemblyId: layerUi.openAssemblyId,
    markerUi: { tracks: filter.tracks, shapesVisible, clusteringEnabled },
  });

  const [followCamera] = useState(() =>
    createFollowCamera({
      jumpTo: (position) => mapRef.current?.jumpTo({ center: [position.lng, position.lat] }),
      onTrackingLost: () => void onTrackingLostRef.current?.(),
    }),
  );

  const [assemblyRules] = useState(() =>
    createAssemblyRules({
      onCollapse: (rootId) => latestRef.current.updateOpenOnMap({ type: "group-hidden", rootId }),
      onExpand: (rootId) => latestRef.current.handleAssemblyExpand(rootId),
    }),
  );

  // the anchors of legible paths, which stand alone instead of clustering
  const pathAnchorIdsRef = useRef<ReadonlySet<string>>(new Set());
  const lastSelectedIdRef = useRef<string | null>(null);

  const setMarkerUi = () => {
    engine.setMarkerUi({
      ...latestRef.current.markerUi,
      unclusteredIds: pathAnchorIdsRef.current,
    });
  };

  useLayoutEffect(() => {
    const container = mapRef.current?.getContainer();

    latestRef.current = {
      updateOpenOnMap,
      handleAssemblyExpand,
      afterPathsMoved,
      openAssemblyId: layerUi.openAssemblyId,
      markerUi: { tracks: filter.tracks, shapesVisible, clusteringEnabled },
    };

    renderer.setUi(layerUi);
    renderer.setViewport({
      map: mapRef.current,
      width: container?.clientWidth ?? 1200,
      height: container?.clientHeight ?? 800,
    });
    engine.setIntegerZoom(Math.floor(viewState.zoom));
    setMarkerUi();
    engine.redraw();
  });

  useEffect(
    () =>
      renderer.subscribe((drawn, built, promoted) => {
        const { side } = drawn;
        const { selectedId, trackedId } = side.view;

        pathDataRef.current = built.pathData;
        followCamera(trackedId, trackedId ? entityById(side, trackedId)?.position : undefined);

        // A selection made outside the map, such as in the left panel, restarts the click debounce.
        if (selectedId && selectedId !== lastSelectedIdRef.current) {
          lastLayerClickTimeRef.current = Date.now();
        }

        lastSelectedIdRef.current = selectedId;

        assemblyRules({
          selectedId,
          clusteringEnabled: drawn.context.clusteringEnabled,
          openAssemblyId: latestRef.current.openAssemblyId,
          openAssemblyClustered: built.openAssemblyClustered,
          selectedAssemblyId: built.selectedAssemblyId,
          renderedEntityIds: built.renderedEntityIds,
        });

        if (promoted && touchesMapLayers(promoted)) updatePluginLayers();

        const anchors = new Set(built.pathAnchorIds);

        if (!sameIds(anchors, pathAnchorIdsRef.current)) {
          pathAnchorIdsRef.current = anchors;
          // the engine is mid-commit here, so the new cluster input goes in after it
          queueMicrotask(setMarkerUi);
        }

        latestRef.current.afterPathsMoved();
        onDrawnChangeRef.current?.(sideLookup(side));
      }),
    [],
  );

  useEffect(() => {
    setCursor(
      resolveMapCursor({
        activeTool,
        editablePathId,
        anchors: false,
        picked: false,
        pickedAnchorableEntity: false,
        pickedPathVertex: false,
        dragging: isDraggingRef.current,
      }),
    );
  }, [activeTool, editablePathId]);

  useEffect(() => {
    if (activeTool !== "none") {
      refreshRangeAimRef.current();
      return;
    }
    pathAimPointRef.current = null;
    pathPreviewRef.current = null;
    pathInteractionLayersRef.current = [];
    applyOverlayLayers();
  }, [activeTool, onlineBaseLayer]);

  const handleClick = (info: PickingInfo) => {
    const point = { x: info.x, y: info.y };
    switch (
      resolveMapClick({
        activeTool,
        isDragging: isDraggingRef.current,
        isAnimating: isAnimatingRef.current,
        hasCoordinate: info.coordinate !== undefined,
        picked: info.picked,
        msSinceLayerClick: Date.now() - lastLayerClickTimeRef.current,
      })
    ) {
      case "commit-range":
        commitRangeAtScreenPoint(point);
        return;
      case "commit-placement":
        commitPlacementAtScreenPoint(point, {
          lat: info.coordinate![1]!,
          lng: info.coordinate![0]!,
        });
        return;
      case "clear-selection":
        updateOpenOnMap({ type: "map-cleared" });
        void onEntityClickRef.current?.(null);
        return;
      case "ignore":
        return;
    }
  };

  const handleHover = (info: PickingInfo) => {
    lastHoverPointRef.current = info.x < 0 || info.y < 0 ? null : { x: info.x, y: info.y };
    if (activeToolRef.current === "drawing") updateDrawingPreview(lastHoverPointRef.current);

    const pickedPathVertex =
      info.layer?.id === PATH_VERTEX_LAYER_ID ? findPickedPathVertexTarget(info.object) : null;
    const placing = placingPath();
    if (placing?.drawsAsPath && pointerTypeRef.current !== "touch") {
      // deck signals pointer-leave as a hover at (-1, -1).
      if (info.x < 0 || info.y < 0) clearRangeAim();
      else updateRangeAim({ x: info.x, y: info.y }, pickedPathVertex);
    }
    setCursor(
      resolveMapCursor({
        activeTool,
        editablePathId,
        anchors:
          placing?.anchors === true ||
          (editablePathId !== null && pathAnchors(pathDataRef.current, editablePathId)),
        picked: info.picked,
        pickedAnchorableEntity: findPickedEntityId([info.object]) !== null,
        pickedPathVertex: pickedPathVertex !== null,
        dragging: isDraggingRef.current,
      }),
    );
  };

  const drawingAimPoint = () => {
    // Touch has no hover, so there is no aim point between taps. What has been
    // placed still draws. Only the leg to an unplaced point goes.
    if (pointerTypeRef.current === "touch") return null;
    return lastHoverPointRef.current;
  };

  useEffect(() => {
    updateDrawingPreview(activeTool === "drawing" ? drawingAimPoint() : null);
  }, [activeTool]);

  const lastIntegerZoomRef = useRef(-1);

  const refreshRangeAimAfterMapMove = () => {
    if (activeToolRef.current === "drawing") updateDrawingPreview(drawingAimPoint());
    if (!placingPath()?.drawsAsPath) return;
    const point = pathAimPointRef.current;
    if (point) updateRangeAim(point);
  };

  const handleMove = (evt: ViewStateChangeEvent) => {
    const previousViewport = samplingViewportRef.current?.viewport;
    const viewport = getSamplingViewport();
    refreshRangeAimAfterMapMove();

    const newIntegerZoom = Math.floor(evt.viewState.zoom);
    const integerZoomChanged = newIntegerZoom !== lastIntegerZoomRef.current;

    if (integerZoomChanged) {
      lastIntegerZoomRef.current = newIntegerZoom;
      refreshViewportBounds(true);

      if (!isAnimatingRef.current) updateOpenOnMap({ type: "zoomed", zoom: evt.viewState.zoom });
    }

    if (!integerZoomChanged && gridVisible) refreshViewportBounds();

    if (integerZoomChanged || viewport !== previousViewport) {
      setViewState({
        longitude: evt.viewState.longitude,
        latitude: evt.viewState.latitude,
        zoom: evt.viewState.zoom,
        samplingViewport: viewport,
      });
    }
  };

  const handleMoveEnd = (evt: ViewStateChangeEvent) => {
    refreshRangeAimAfterMapMove();
    refreshViewportBounds();

    lastIntegerZoomRef.current = Math.floor(evt.viewState.zoom);
    // The zoom buttons, the palette, flights and a wheel zoom that starts while the animation flag
    // is up never close at the crossing, so the move's end checks the limits again.
    updateOpenOnMap({ type: "zoomed", zoom: evt.viewState.zoom });

    const next = {
      longitude: evt.viewState.longitude,
      latitude: evt.viewState.latitude,
      zoom: evt.viewState.zoom,
      samplingViewport: getSamplingViewport(),
    };

    // A follow jump moves the centre on every commit, and only the placement reticle draws the centre, so a
    // move renders only for a new zoom or sampling viewport, or while placing.
    setViewState((previous) =>
      isPlacing ||
      previous.zoom !== next.zoom ||
      previous.samplingViewport !== next.samplingViewport
        ? next
        : previous,
    );
    void onViewChange?.(evt.viewState.latitude, evt.viewState.longitude, evt.viewState.zoom);
    // Delay clearing animation flag to let layers re-render after zoom.
    // A move that started meanwhile, including one that interrupted this one, clears the flag when it ends.
    setTimeout(() => {
      if (!mapRef.current?.isMoving()) isAnimatingRef.current = false;
    }, 200);
  };

  return (
    <div
      style={{ width: "100%", height: "100%", position: "relative", zIndex: 0 }}
      onPointerDown={(event) => {
        if (event.pointerType !== pointerTypeRef.current) {
          pointerTypeRef.current = event.pointerType;
          setPointerType(event.pointerType);
        }
        pressRef.current = { t: performance.now(), x: event.clientX, y: event.clientY };
        void onPointerTypeChange?.(event.pointerType);
      }}
      onPointerUp={(event) => {
        const press = pressRef.current;
        pressRef.current = null;
        if (!press) return;
        commitRangeAfterSlippedClick(
          event,
          performance.now() - press.t,
          Math.hypot(event.clientX - press.x, event.clientY - press.y),
        );
      }}
    >
      <MapGL
        ref={mapRef}
        mapStyle={mapStyle.style}
        attributionControl={false}
        initialViewState={resolvedInitialView}
        onMove={handleMove}
        onMoveEnd={handleMoveEnd}
        onLoad={handleMapLoad}
        // A map already loaded when the handler attaches never fires onLoad, so idle
        // is the fallback that wires the actions. handleMapLoad guards itself.
        onIdle={handleMapLoad}
        onDragStart={() => {
          if (dragTimeoutRef.current) {
            clearTimeout(dragTimeoutRef.current);
            dragTimeoutRef.current = null;
          }
          isDraggingRef.current = true;
          setCursor("grabbing");
        }}
        onDragEnd={() => {
          setCursor("grab");
          dragTimeoutRef.current = setTimeout(() => {
            isDraggingRef.current = false;
            dragTimeoutRef.current = null;
          }, 300);
        }}
        dragRotate={false}
        pitchWithRotate={false}
        touchPitch={false}
      >
        <DeckGLOverlay
          pickingRadius={PATH_VERTEX_PICK_RADIUS}
          onClick={handleClick}
          onHover={handleHover}
          onAfterRender={engine.onAfterRender}
          onOverlayReady={handleOverlayReady}
        />
        <ScaleControl position="bottom-left" maxWidth={100} unit="metric" />
      </MapGL>
      {isPlacing && (
        <CenterReticle
          baseLayer={onlineBaseLayer ?? "dark"}
          coordinateColors={placementCoordColors}
          position={{ lat: viewState.latitude, lng: viewState.longitude }}
        />
      )}
    </div>
  );
}
