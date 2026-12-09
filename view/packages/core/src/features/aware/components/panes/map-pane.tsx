import { decodeJson, encodeJson, type Json } from "@hydris/map-engine/engine/json";
import { movePathPoint } from "@hydris/map-engine/geometry/path-geometry";
import type { GeoPosition, MapInset, PathPoint } from "@hydris/map-engine/types";
import { toast } from "@hydris/ui/lib/sonner";
import { useActiveColorScheme, useThemeColors } from "@hydris/ui/lib/theme";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import type { LayoutChangeEvent, LayoutRectangle } from "react-native";
import { View } from "react-native";
import { useShallow } from "zustand/react/shallow";

import { errorMessage } from "../../../../lib/api/error-message";
import { useEntityMutation } from "../../../../lib/api/use-entity-mutation";
import { baseUrl } from "../../../../lib/api/world-client";
import { type ReportMapInset, updateMapInset } from "../../hooks/use-map-control-inset";
import { MapAttribution } from "../../map-search";
import type { MapViewRef } from "../../map-view";
import MapView from "../../map-view";
import { useEntityStore } from "../../store/entity-store";
import {
  clearFlyToTarget,
  registerMapRef,
  setCurrentView,
  setMapViewport,
  setPointerType,
  unregisterMapRef,
  useMapEngineStore,
} from "../../store/map-engine-store";
import {
  selectActiveShape,
  selectActiveTool,
  selectArmedRange,
  selectDrawingId,
  selectEditingEntityId,
  selectIsPlacing,
  useMapModeStore,
} from "../../store/map-mode-store";
import { useMapStore } from "../../store/map-store";
import { useOverlayStore } from "../../store/overlay-store";
import { useRadialMenuStore } from "../../store/radial-menu-store";
import { saveFinished } from "../../store/save-finished";
import { useSelectionStore } from "../../store/selection-store";
import { useStoreHydrated } from "../../store/use-store-hydrated";
import { mapBaseLayer } from "../../utils/offline-basemap";
import { createStoreMapPusher, type StoreMapPusher } from "../../utils/store-map-pusher";
import { readPathPoints, transformEntity } from "../../utils/transform-entities";
import { RadialMenuController } from "../radial-menu/radial-menu-controller";
import { MapControls } from "./map-controls";
import { MapStepLine } from "./map-step-line";

const VIEW_PERSIST_DEBOUNCE_MS = 250;

async function handlePathInsert(pathId: string, sourceIndex: number, pointJson: Json<PathPoint>) {
  const point = decodeJson(pointJson);
  useMapModeStore.getState().insertPoint(pathId, sourceIndex, point);
}

export function MapPane() {
  const localRef = useRef<MapViewRef>(null);
  const paneViewRef = useRef<View | null>(null);
  const paneOffsetRef = useRef({ x: 0, y: 0 });
  const [paneLayout, setPaneLayout] = useState<LayoutRectangle | null>(null);

  const [controlInsets, setControlInsets] = useState<ReadonlyMap<string, MapInset>>(
    () => new Map(),
  );

  const mapInsets = useMemo(() => [...controlInsets.values()], [controlInsets]);

  const reportInset = useCallback<ReportMapInset>((name, inset) => {
    setControlInsets((previous) => updateMapInset(previous, name, inset));
  }, []);

  const measurePaneLayout = useCallback((event: LayoutChangeEvent) => {
    setPaneLayout(event.nativeEvent.layout);
    paneViewRef.current?.measureInWindow((x, y) => {
      paneOffsetRef.current = { x, y };
    });
  }, []);

  const savedView = useMapStore((state) => state.savedView);
  const localViewRef = useRef(savedView ?? { lat: 0, lng: 0, zoom: 2 });
  const viewPersistTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const colorScheme = useActiveColorScheme();
  const selectedEntityId = useSelectionStore((state) => state.selectedEntityId);
  const isFollowing = useSelectionStore((state) => state.isFollowing);
  const offlineBasemapId = useMapStore((state) => state.offlineBasemapId);
  const layer = useMapStore((state) => state.layer);

  const baseLayer = useEntityStore(() => mapBaseLayer(offlineBasemapId, layer));
  const hydrated = useStoreHydrated(useMapStore.persist);
  const tracks = useOverlayStore((state) => state.tracks);
  const sensors = useOverlayStore((state) => state.sensors);
  const visualization = useOverlayStore((state) => state.visualization);
  const gridVisible = visualization.mgrsGrid;
  const hiddenLayers = useOverlayStore((state) => state.hiddenLayers);
  const layerOpacity = useOverlayStore((state) => state.layerOpacity);
  const bullseyeCenter = useMapModeStore((state) => state.bullseye);
  const paths = useMapModeStore((state) => state.paths);
  const activeShape = useMapModeStore(selectActiveShape);
  const armedRange = useMapModeStore(selectArmedRange);
  const drawingId = useMapModeStore(selectDrawingId);
  const activeTool = useMapModeStore(selectActiveTool);
  const editingEntityId = useMapModeStore(selectEditingEntityId);
  const isPlacing = useMapModeStore(selectIsPlacing);

  const anchorablePaths = useMemo(() => {
    const ranges = paths.filter((path) => path.kind === "range");

    return armedRange ? [...ranges, armedRange] : ranges;
  }, [paths, armedRange]);

  const rangeAnchorEntities = useEntityStore(
    useShallow((state) =>
      anchorablePaths.flatMap((path) =>
        path.points.map((point) =>
          point.type === "entity" ? state.entities.get(point.entityId) : undefined,
        ),
      ),
    ),
  );

  const { updateRb } = useEntityMutation();
  const primaryRef = useMapEngineStore((s) => s.primaryRef);
  const isPrimary = primaryRef === localRef;

  useEffect(() => {
    if (!isPrimary) return;
    setMapViewport(paneLayout);

    return () => setMapViewport(null);
  }, [isPrimary, paneLayout]);

  const t = useThemeColors();

  const placementCoordColors = useMemo(
    () => ({ bg: t.paneHeaderBg, border: t.borderSubtle, text: t.foreground }),
    [t.paneHeaderBg, t.borderSubtle, t.foreground],
  );

  useEffect(() => {
    const positions = new Map<string, GeoPosition>();
    let index = 0;

    for (const path of anchorablePaths) {
      for (const point of path.points) {
        const entity = rangeAnchorEntities[index];
        index += 1;

        if (point.type !== "entity" || !entity) continue;

        const position = transformEntity(entity)?.position;

        if (position) positions.set(point.entityId, position);
      }
    }

    useMapModeStore.getState().updateAnchorPositions(positions);
  }, [rangeAnchorEntities, anchorablePaths]);

  useEffect(() => {
    registerMapRef(localRef);

    if (savedView) {
      setCurrentView(savedView.lat, savedView.lng, savedView.zoom);
    }

    return () => {
      unregisterMapRef(localRef);
    };
  }, []);

  const pusherRef = useRef<StoreMapPusher | null>(null);
  // a reloaded webview announces its handle again, and its empty map needs a fresh pusher
  const [handleReadyCount, setHandleReadyCount] = useState(0);
  const trackedId = isFollowing && selectedEntityId ? selectedEntityId : null;

  const mapView = {
    detectionsVisible: visualization.detections,
    selectedId: selectedEntityId,
    trackedId,
  };

  const mapViewRef = useRef(mapView);

  useEffect(() => {
    mapViewRef.current = mapView;
    pusherRef.current?.setView(mapView);
  }, [visualization.detections, selectedEntityId, trackedId]);

  useEffect(() => {
    if (handleReadyCount === 0) return;

    const pusher = createStoreMapPusher((delta, seq) => {
      localRef.current?.pushDelta(encodeJson(delta), seq);
    }, mapViewRef.current);

    pusherRef.current = pusher;
    pusher.changed();

    return () => {
      pusher.stop();
      pusherRef.current = null;
    };
  }, [handleReadyCount]);

  const filterJson = encodeJson({ tracks, sensors });

  useEffect(() => {
    let cancelled = false;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;

    const push = () => {
      if (cancelled) return;

      retryTimer = null;
      const ref = localRef.current;

      if (!ref || typeof ref.pushSettings !== "function") {
        retryTimer = setTimeout(push, 100);

        return;
      }

      ref.pushSettings(
        baseLayer,
        filterJson,
        visualization.coverage,
        visualization.shapes,
        visualization.trackHistory,
        visualization.clustering,
        gridVisible,
      );
    };

    push();

    return () => {
      cancelled = true;

      if (retryTimer) clearTimeout(retryTimer);
    };
  }, [
    baseLayer,
    filterJson,
    visualization.coverage,
    visualization.shapes,
    gridVisible,
    visualization.trackHistory,
    visualization.clustering,
  ]);

  useEffect(() => {
    let cancelled = false;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;

    const push = () => {
      if (cancelled) return;

      retryTimer = null;
      const ref = localRef.current;

      if (!ref || typeof ref.pushBullseye !== "function") {
        retryTimer = setTimeout(push, 100);

        return;
      }

      ref.pushBullseye(bullseyeCenter ? encodeJson(bullseyeCenter) : null);
    };

    push();

    return () => {
      cancelled = true;

      if (retryTimer) clearTimeout(retryTimer);
    };
  }, [bullseyeCenter]);

  const pathsJson = encodeJson(activeShape ? [...paths, activeShape] : paths);

  useEffect(() => {
    let cancelled = false;
    let retryTimer: ReturnType<typeof setTimeout> | null = null;

    const push = () => {
      if (cancelled) return;

      retryTimer = null;
      const ref = localRef.current;

      if (!ref || typeof ref.pushPaths !== "function") {
        retryTimer = setTimeout(push, 100);

        return;
      }

      ref.pushPaths(pathsJson, drawingId, activeTool, editingEntityId);
    };

    push();

    return () => {
      cancelled = true;

      if (retryTimer) clearTimeout(retryTimer);
    };
  }, [pathsJson, drawingId, activeTool, editingEntityId]);

  const hiddenLayersJson = encodeJson(Object.keys(hiddenLayers));

  useEffect(() => {
    let cancelled = false;

    const push = () => {
      if (cancelled) return;

      const ref = localRef.current;

      if (!ref || typeof ref.pushHiddenLayers !== "function") {
        setTimeout(push, 100);

        return;
      }

      ref.pushHiddenLayers(hiddenLayersJson);
    };

    push();

    return () => {
      cancelled = true;
    };
  }, [hiddenLayersJson]);

  const layerOpacityJson = encodeJson(layerOpacity);

  useEffect(() => {
    let cancelled = false;

    const push = () => {
      if (cancelled) return;

      const ref = localRef.current;

      if (!ref || typeof ref.pushLayerOpacity !== "function") {
        setTimeout(push, 100);

        return;
      }

      ref.pushLayerOpacity(layerOpacityJson);
    };

    push();

    return () => {
      cancelled = true;
    };
  }, [layerOpacityJson]);

  const handleMapClick = async (pointJson: Json<PathPoint>) => {
    const point = decodeJson(pointJson);
    await saveFinished(useMapModeStore.getState().placePoint(point));
  };

  const handleSavedPathsArrived = async (pathIdsJson: Json<string[]>) => {
    for (const pathId of decodeJson(pathIdsJson)) {
      useMapModeStore.getState().removePath(pathId);
    }
  };

  const handleDoubleClickFinish = async () => {
    await saveFinished(useMapModeStore.getState().finishByGesture());
  };

  const handlePathCommit = async (
    pathId: string,
    sourceIndex: number,
    pointJson: Json<PathPoint>,
  ) => {
    const point = decodeJson(pointJson);
    const modes = useMapModeStore.getState();

    if (pathId === selectEditingEntityId(modes)) {
      modes.movePoint(pathId, sourceIndex, point);

      return;
    }

    const entity = useEntityStore.getState().entities.get(pathId);
    const current = entity && readPathPoints(entity);

    if (!entity || !current) {
      modes.movePoint(pathId, sourceIndex, point);

      return;
    }

    try {
      await updateRb(entity, movePathPoint(current, sourceIndex, point));
    } catch (err) {
      toast.error(errorMessage(err) || "Failed to move range and bearing point");
      throw err;
    }
  };

  const handleEntityClick = async (id: string | null) => {
    const { selectedEntityId: sel, select } = useSelectionStore.getState();

    if (id) {
      select(sel === id ? null : id);
    } else if (sel) {
      select(null);
    }
  };

  const flyToTarget = useMapEngineStore((s) => (isPrimary ? s.flyToTarget : null));

  if (!hydrated) {
    return <View style={{ flex: 1 }} className="bg-background" />;
  }

  return (
    <View style={{ flex: 1 }}>
      <View ref={paneViewRef} className="bg-background flex-1" onLayout={measurePaneLayout}>
        <MapView
          dom={{ style: { position: "absolute", top: 0, right: 0, bottom: 0, left: 0 } }}
          ref={localRef}
          flyToTarget={flyToTarget}
          baseLayer={baseLayer}
          apiBase={baseUrl}
          colorScheme={colorScheme}
          bgColor="rgb(22, 22, 22)"
          initialLat={savedView?.lat}
          initialLng={savedView?.lng}
          initialZoom={savedView?.zoom}
          coverageVisible={visualization.coverage}
          shapesVisible={visualization.shapes}
          gridVisible={gridVisible}
          mapInsets={mapInsets}
          trackHistoryVisible={visualization.trackHistory}
          clusteringEnabled={visualization.clustering}
          isPlacing={isPlacing && isPrimary}
          placementCoordColors={placementCoordColors}
          onEntityClick={handleEntityClick}
          onMapClick={handleMapClick}
          onPathCommit={handlePathCommit}
          onPathInsert={handlePathInsert}
          onDoubleClickFinish={handleDoubleClickFinish}
          onSavedPathsArrived={handleSavedPathsArrived}
          onRadialRequest={async (entityId, screenX, screenY, lat, lng) => {
            if (!isPrimary) return;

            if (entityId) {
              const selection = useSelectionStore.getState();

              if (selection.selectedEntityId !== entityId) selection.select(entityId);
            }

            const entity = entityId ? useEntityStore.getState().entities.get(entityId) : undefined;
            const offset = paneOffsetRef.current;
            useRadialMenuStore
              .getState()
              .openFor(entity ?? null, screenX + offset.x, screenY + offset.y, lat, lng);
          }}
          onTrackingLost={async () => useSelectionStore.setState({ isFollowing: false })}
          onHandleReady={async () => setHandleReadyCount((count) => count + 1)}
          onDeltaDrawn={async (seq) => {
            pusherRef.current?.drawn(seq);
          }}
          onDeltaFailed={async (seq) => {
            pusherRef.current?.rebuild(seq);
          }}
          onPointerTypeChange={async (pointerType) => {
            setPointerType(pointerType);
          }}
          // The map reports views before it acts on a new target, so this drops the target only once
          // the map flew. A layout remount then cannot fire it again.
          onFlyToDone={async (commandId) => {
            if (useMapEngineStore.getState().flyToTarget?.commandId === commandId)
              clearFlyToTarget();
          }}
          onViewChange={async (lat, lng, zoom) => {
            localViewRef.current = { lat, lng, zoom };

            if (isPrimary) {
              setCurrentView(lat, lng, zoom);

              if (viewPersistTimer.current) clearTimeout(viewPersistTimer.current);
              viewPersistTimer.current = setTimeout(() => {
                useMapStore.getState().setSavedView({ lat, lng, zoom });
              }, VIEW_PERSIST_DEBOUNCE_MS);
            }
          }}
        />
      </View>
      <View
        style={{ position: "absolute", top: 0, right: 0, bottom: 0, left: 0 }}
        pointerEvents="box-none"
      >
        <MapControls
          mapRef={localRef}
          viewRef={localViewRef}
          paneRef={paneViewRef}
          paneLayout={paneLayout}
          onInsetChange={reportInset}
        />
        <MapAttribution />
        {isPrimary && <MapStepLine />}
      </View>
      {isPrimary && <RadialMenuController />}
    </View>
  );
}
