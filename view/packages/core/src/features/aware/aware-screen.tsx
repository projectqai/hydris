import type { EditKind } from "@hydris/map-engine/types";
import {
  initialPaletteState,
  type PaletteMode,
  type PaletteState,
  paletteStateAt,
} from "@hydris/ui/command-palette/palette-reducer";
import { KeyboardProvider, type KeyPress, useBlockKeys } from "@hydris/ui/keyboard";
import {
  CollapsedSizeContext,
  ComponentRegistryContext,
  LayoutEditingContext,
  LeafRendererContext,
} from "@hydris/ui/layout/contexts";
import { LayoutRenderer } from "@hydris/ui/layout/layout-renderer";
import { setPaneEntityId } from "@hydris/ui/layout/tree-utils";
import type {
  LayoutEditingContextValue,
  NodePath,
  PaneContent,
  WidgetGroup,
  WidgetPickerState,
} from "@hydris/ui/layout/types";
import { toast } from "@hydris/ui/lib/sonner";
import { isBlockedWhileLocked, isPaletteShortcut, ScreenLockContext } from "@hydris/ui/screen-lock";
import type { Entity } from "@projectqai/proto/world";
import { type ComponentType, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { View } from "react-native";
import Animated, { ReduceMotion, useSharedValue, withTiming } from "react-native-reanimated";
import { scheduleOnRN } from "react-native-worklets";

import { errorMessage } from "../../lib/api/error-message";
import { useEntityMutation } from "../../lib/api/use-entity-mutation";
import { getEntityName } from "../../lib/api/use-track-utils";
import { buildShareViewUrl, copyShareableLink } from "../../lib/use-url-params";
import { DropZone } from "../mission-pack/drop-zone";
import { CameraPaneProvider } from "./camera-pane-context";
import { CommandPalette } from "./components/command-palette/command-palette";
import { CoordinateEntryModal } from "./components/coordinate-entry-modal";
import { PaneEntityPickerModal } from "./components/layout/pane-entity-picker-modal";
import { PaneShell } from "./components/layout/pane-shell";
import { WidgetPickerModal } from "./components/layout/widget-picker-modal";
import { FloatingChatInput } from "./components/panes/floating-chat-input";
import { BullseyeBarContent } from "./components/top-bar/bullseye-bar-content";
import { DrawingBarContent } from "./components/top-bar/drawing-bar-content";
import { EditBarContent } from "./components/top-bar/edit-bar-content";
import { PlacementBarContent } from "./components/top-bar/placement-bar-content";
import { RangeBarContent } from "./components/top-bar/range-bar-content";
import { TopBar } from "./components/top-bar/top-bar";
import { useUpdateBanner } from "./components/update-banner";
import { Z } from "./constants";
import { useDeepLink } from "./hooks/use-deep-link";
import { useEscapeHandler } from "./hooks/use-escape-handler";
import { useLayoutManager } from "./hooks/use-layout-manager";
import { collapsedSizeOf, COMPONENT_LABELS, COMPONENT_REGISTRY } from "./layouts";
import { PaletteContext, type PaletteContextValue } from "./palette-context";
import { PIPProvider } from "./pip-context";
import { PIPPlayer } from "./pip-player";
import { PlacementContext, type PlacementContextValue } from "./placement-context";
import { PRESETS } from "./presets";
import { useChatStore } from "./store/chat-store";
import { useEntityStore } from "./store/entity-store";
import { followAppVisibility } from "./store/follow-app-visibility";
import { mapEngineActions, useMapEngineStore } from "./store/map-engine-store";
import {
  attachModeFader,
  type CoordDraft,
  type PlacementOptions,
  selectArmedTool,
  selectCanFinishPath,
  selectEditingEntityId,
  selectEditKind,
  selectEditPending,
  selectEditRings,
  selectIsCustomizing,
  selectPathPointCount,
  selectPathPointsRemaining,
  selectPathRings,
  selectPlacement,
  selectSwapSourceId,
  useMapModeStore,
} from "./store/map-mode-store";
import { useMissionKitStore } from "./store/mission-kit-store";
import { useRadialMenuStore } from "./store/radial-menu-store";
import { saveFinished } from "./store/save-finished";
import { TOOL } from "./utils/map-paths";
import { shareViewUrlDeps, shownDetailTabOfSelection } from "./utils/share-view-url-deps";

type AwareContentProps = {
  additionalWidgets?: WidgetGroup[];
  commandButtonRight?: boolean;
};

function presetIndex(e: KeyPress) {
  if (!e.key.startsWith("F") || e.altKey || e.metaKey || e.ctrlKey) return -1;

  const idx = parseInt(e.key.slice(1), 10) - 1;

  return idx >= 0 && idx < PRESETS.length ? idx : -1;
}

// preset keys pass the lock so their handler can still block the browser default
const isBlockedExceptPresetKeys = (e: KeyPress) => isBlockedWhileLocked(e) && presetIndex(e) < 0;

function useModeBarTransition(active: boolean) {
  const progress = useSharedValue(active ? 1 : 0);
  const [mounted, setMounted] = useState(active);

  useEffect(() => {
    if (active) {
      setMounted(true);
      progress.value = withTiming(1, { duration: 280, reduceMotion: ReduceMotion.System });
      return;
    }
    progress.value = withTiming(
      0,
      { duration: 220, reduceMotion: ReduceMotion.System },
      (finished) => {
        if (finished) scheduleOnRN(setMounted, false);
      },
    );
  }, [active, progress]);

  return { mounted, progress };
}

function AwareContent({ additionalWidgets, commandButtonRight }: AwareContentProps) {
  const additionalComponentIds = useMemo(
    () => additionalWidgets?.flatMap((g) => g.widgets.map((w) => w.id)),
    [additionalWidgets],
  );

  const {
    activePresetId,
    layoutTree,
    totalPanes,
    mapVisible,
    isLayoutModified,
    layoutOpacity,
    handlePresetSelect,
    handleSplit,
    handleRemove,
    handleSwapStart,
    handleSwapTarget,
    handleResetToPreset,
    handleChangeContent,
    handleRatioChange,
    handleOpenTimeline,
    applyExternalLayout,
    saveCustomTree,
    clearCustomTree,
  } = useLayoutManager(additionalComponentIds);

  const isCustomizing = useMapModeStore(selectIsCustomizing);
  const swapSourceId = useMapModeStore(selectSwapSourceId);
  const [isScreenLocked, setIsScreenLocked] = useState(false);
  const customizeProgress = useSharedValue(0);
  const isTouchInput = useMapEngineStore((s) => s.pointerType === "touch");
  const armedTool = useMapModeStore(selectArmedTool);
  const rangeActive = armedTool === "range";
  const drawingKind = armedTool === "range" || armedTool === "bullseye" ? null : armedTool;
  const bullseyePlacing = armedTool === "bullseye";
  const pathPointsLeft = useMapModeStore(selectPathPointsRemaining);
  const pathCanUndo = useMapModeStore(selectPathPointCount) > 0;
  const pathRings = useMapModeStore(selectPathRings);
  const pathCanFinish = useMapModeStore(selectCanFinishPath);
  const editingEntityId = useMapModeStore(selectEditingEntityId);
  const editKind = useMapModeStore(selectEditKind);
  const editingRings = useMapModeStore(selectEditRings);
  const editCanUndo = useMapModeStore(selectEditPending);
  const lastEditKindRef = useRef<EditKind>("range");

  if (editKind) lastEditKindRef.current = editKind;

  const editingKind = lastEditKindRef.current;

  const placement = useMapModeStore(selectPlacement);
  const placementProgress = useSharedValue(0);
  const isPlacing = placement !== null;
  const { mounted: bullseyeBarMounted, progress: bullseyeProgress } = useModeBarTransition(
    bullseyePlacing && !isPlacing && !isCustomizing,
  );
  const { mounted: rangeBarMounted, progress: rangeProgress } = useModeBarTransition(
    rangeActive && !isPlacing && !isCustomizing,
  );
  const { mounted: drawBarMounted, progress: drawProgress } = useModeBarTransition(
    drawingKind !== null && !isPlacing && !isCustomizing,
  );
  const { mounted: editBarMounted, progress: editProgress } = useModeBarTransition(
    editingEntityId !== null && !isPlacing && !isCustomizing,
  );
  const { updateEntityLocation } = useEntityMutation();

  useEffect(
    () =>
      attachModeFader({
        in: (kind) => {
          const progress = kind === "placement" ? placementProgress : customizeProgress;

          progress.value = withTiming(1, { duration: 280 });
        },
        out: (kind, done) => {
          const progress = kind === "placement" ? placementProgress : customizeProgress;

          progress.value = withTiming(0, { duration: 220 }, (finished) => {
            if (finished) scheduleOnRN(done);
          });
        },
      }),
    [customizeProgress, placementProgress],
  );

  const [paletteState, setPaletteState] = useState<PaletteState | null>(null);
  const openPalette = useCallback((mode: PaletteMode = { kind: "root" }) => {
    useRadialMenuStore.getState().close();
    setPaletteState(paletteStateAt(mode));
  }, []);

  const closePalette = useCallback(() => setPaletteState(null), []);
  const paletteCtx = useMemo<PaletteContextValue>(() => ({ open: openPalette }), [openPalette]);

  const [pickerState, setPickerState] = useState<WidgetPickerState>(null);
  const openPicker: LayoutEditingContextValue["openPicker"] = useCallback(
    (path, currentContent) => setPickerState({ path, currentContent }),
    [],
  );
  const closePicker = useCallback(() => setPickerState(null), []);

  const [entityPickerState, setEntityPickerState] = useState<{
    path: NodePath;
    content: PaneContent;
  } | null>(null);
  const openEntityPicker: LayoutEditingContextValue["openEntityPicker"] = useCallback(
    (path, content) => setEntityPickerState({ path, content }),
    [],
  );
  const closeEntityPicker = useCallback(() => setEntityPickerState(null), []);

  useDeepLink(mapVisible, { applyExternalLayout, openPalette });

  const openMissionHealth = useCallback(
    () => openPalette({ kind: "mission-health" }),
    [openPalette],
  );

  const openHistoryImport = useCallback(
    () => openPalette({ kind: "history-import" }),
    [openPalette],
  );

  const enterCustomize = useCallback(
    () => useMapModeStore.getState().enter({ kind: "customize" }),
    [],
  );

  const exitCustomize = useCallback(() => useMapModeStore.getState().exit("customize"), []);

  const enterPlacement = useCallback(
    (entity: Entity, options?: PlacementOptions) => {
      if (!mapVisible) {
        toast.error("Add a map to a pane first to position entities");
        return;
      }

      useMapModeStore.getState().enter({ kind: "placement", entity, options });
      setPaletteState(null);
    },
    [mapVisible],
  );

  const confirmPlacement = useCallback(
    () =>
      useMapModeStore.getState().confirmPlacement(async (shown, view) => {
        if (!useEntityStore.getState().entities.has(shown.entity.id)) {
          toast.error("Entity no longer available");

          return;
        }

        const altitude = shown.pendingAltitude ?? undefined;

        try {
          if (shown.onConfirm) {
            await shown.onConfirm({ lat: view.lat, lng: view.lng, alt: altitude });
          } else {
            await updateEntityLocation(shown.entity, {
              latitude: view.lat,
              longitude: view.lng,
              altitude,
            });
          }

          toast.success(`Position set for ${getEntityName(shown.entity)}`);
        } catch (err) {
          toast.error(errorMessage(err) || "Failed to set position");
        }
      }),
    [updateEntityLocation],
  );

  const applyTypedCoords = useCallback((coords: CoordDraft) => {
    mapEngineActions.flyTo(coords.latitude, coords.longitude, undefined, 0);
    useMapModeStore
      .getState()
      .updatePlacement({ pendingAltitude: coords.altitude ?? null, coordEntry: null });
  }, []);

  const openCoordEntry = useCallback(() => {
    const shown = selectPlacement(useMapModeStore.getState());
    const view = mapEngineActions.getView();
    useMapModeStore.getState().updatePlacement({
      coordEntry: {
        latitude: view.lat,
        longitude: view.lng,
        altitude: shown?.pendingAltitude ?? shown?.entity.geo?.altitude,
      },
    });
  }, []);

  const closeCoordEntry = useCallback(
    () => useMapModeStore.getState().updatePlacement({ coordEntry: null }),
    [],
  );

  const placementCtx = useMemo<PlacementContextValue>(
    () => ({ enterPlacement, canPlace: mapVisible }),
    [enterPlacement, mapVisible],
  );

  useEffect(() => {
    if (isPlacing && !mapVisible) useMapModeStore.getState().exit("placement");
  }, [isPlacing, mapVisible]);

  const handleShareView = useCallback(() => {
    const fullUrl = buildShareViewUrl(
      shareViewUrlDeps({
        getMapView: () => mapEngineActions.getView(),
        getTab: shownDetailTabOfSelection,
      }),
    );

    if (fullUrl) void copyShareableLink(fullUrl);
  }, []);

  useEscapeHandler({
    entityPickerOpen: entityPickerState !== null,
    closeEntityPicker,
    widgetPickerOpen: pickerState !== null,
    closeWidgetPicker: closePicker,
  });

  const extendedRegistry = useMemo(() => {
    if (!additionalWidgets?.length) return null;
    const components: Record<string, ComponentType> = { ...COMPONENT_REGISTRY };
    const labels: Record<string, string> = { ...COMPONENT_LABELS };
    for (const group of additionalWidgets) {
      for (const w of group.widgets) {
        if (w.component) components[w.id] = w.component;
        labels[w.id] = w.label;
      }
    }
    return { components, labels };
  }, [additionalWidgets]);

  const keysBlocked = isScreenLocked && !paletteState;

  useEffect(() => {
    if (process.env.EXPO_OS !== "web") return;
    const handler = (e: KeyboardEvent) => {
      if (isPaletteShortcut(e)) {
        e.preventDefault();
        setPaletteState((v) => {
          if (v) return null;
          useRadialMenuStore.getState().close();

          return initialPaletteState;
        });
        return;
      }

      const idx = presetIndex(e);

      if (idx >= 0) {
        e.preventDefault();

        if (!isScreenLocked) handlePresetSelect(PRESETS[idx]!.id);
      }
    };
    window.addEventListener("keydown", handler);
    return () => window.removeEventListener("keydown", handler);
  }, [handlePresetSelect, isScreenLocked]);

  useBlockKeys(keysBlocked ? isBlockedExceptPresetKeys : null);

  const editingCtx = useMemo<LayoutEditingContextValue>(
    () => ({
      customizeProgress,
      isCustomizing,
      onSplit: handleSplit,
      onRemove: handleRemove,
      onChangeContent: handleChangeContent,
      onRatioChange: handleRatioChange,
      totalPanes,
      swapSourceId,
      onSwapStart: handleSwapStart,
      onSwapTarget: handleSwapTarget,
      pickerState,
      openPicker,
      closePicker,
      openEntityPicker,
    }),
    [
      isCustomizing,
      totalPanes,
      swapSourceId,
      pickerState,
      handleSplit,
      handleRemove,
      handleChangeContent,
      handleRatioChange,
      handleSwapStart,
      handleSwapTarget,
      openPicker,
      closePicker,
      openEntityPicker,
    ],
  );

  const modeBar = isPlacing
    ? {
        progress: placementProgress,
        isActive: isPlacing,
        content: (
          <PlacementBarContent
            onConfirm={confirmPlacement}
            onAbort={() => useMapModeStore.getState().abortPlacement()}
            onTypeCoordinates={openCoordEntry}
          />
        ),
      }
    : bullseyeBarMounted
      ? {
          progress: bullseyeProgress,
          isActive: bullseyePlacing && !isCustomizing,
          content: (
            <BullseyeBarContent onCancel={() => useMapModeStore.getState().exit("bullseye")} />
          ),
        }
      : drawBarMounted
        ? {
            progress: drawProgress,
            isActive: drawingKind !== null && !isCustomizing,
            content: (
              <DrawingBarContent
                isTouchInput={isTouchInput}
                kind={drawingKind}
                label={drawingKind ? TOOL[drawingKind].label : ""}
                canUndo={pathCanUndo}
                rings={pathRings}
                onRingsChange={(rings) => useMapModeStore.getState().setRings(rings)}
                onFinish={
                  pathPointsLeft === null && pathCanFinish
                    ? () => void saveFinished(useMapModeStore.getState().finish())
                    : undefined
                }
                onUndo={() => useMapModeStore.getState().undo()}
                onCancel={() => useMapModeStore.getState().exit("drawing")}
              />
            ),
          }
        : editBarMounted
          ? {
              progress: editProgress,
              isActive: editingEntityId !== null && !isCustomizing,
              content: (
                <EditBarContent
                  isTouchInput={isTouchInput}
                  kind={editingKind}
                  canUndo={editCanUndo}
                  rings={TOOL[editingKind].rings ? editingRings : undefined}
                  onRingsChange={(rings) => useMapModeStore.getState().setRings(rings)}
                  onUndo={() => useMapModeStore.getState().undo()}
                  onEnd={() => void saveFinished(useMapModeStore.getState().finish())}
                />
              ),
            }
          : rangeBarMounted
            ? {
                progress: rangeProgress,
                isActive: rangeActive && !isCustomizing,
                content: (
                  <RangeBarContent
                    isTouchInput={isTouchInput}
                    label={TOOL.range.label}
                    canUndo={pathCanUndo}
                    onFinish={() => {
                      void saveFinished(useMapModeStore.getState().finish());
                    }}
                    onUndo={() => useMapModeStore.getState().undo()}
                  />
                ),
              }
            : null;

  return (
    <ScreenLockContext.Provider value={isScreenLocked}>
      <PlacementContext.Provider value={placementCtx}>
        <PaletteContext.Provider value={paletteCtx}>
          <View className="bg-background flex-1">
            <TopBar
              activePresetId={activePresetId}
              onPresetSelect={handlePresetSelect}
              onOpenTimeline={handleOpenTimeline}
              customizeProgress={customizeProgress}
              isCustomizing={isCustomizing}
              onCustomize={enterCustomize}
              onDone={exitCustomize}
              isLayoutModified={!!isLayoutModified}
              onResetToPreset={handleResetToPreset}
              commandButtonRight={commandButtonRight}
              isScreenLocked={isScreenLocked}
              mode={modeBar}
            />

            <View style={{ flex: 1 }}>
              <View
                // the overlay below stops touches only; inert also keeps focus and typing out
                // @ts-expect-error inert is a React Native Web prop
                inert={isScreenLocked}
                className="flex flex-1"
              >
                <ComponentRegistryContext.Provider value={extendedRegistry}>
                  <LayoutEditingContext.Provider value={editingCtx}>
                    <LeafRendererContext.Provider value={PaneShell}>
                      <CollapsedSizeContext value={collapsedSizeOf}>
                        <Animated.View style={[{ flex: 1 }, layoutOpacity]}>
                          <LayoutRenderer node={layoutTree} />
                        </Animated.View>
                      </CollapsedSizeContext>
                    </LeafRendererContext.Provider>
                  </LayoutEditingContext.Provider>
                </ComponentRegistryContext.Provider>
              </View>
              {isScreenLocked && (
                <View
                  style={{
                    position: "absolute",
                    top: 0,
                    left: 0,
                    right: 0,
                    bottom: 0,
                    zIndex: Z.SCREEN_LOCK,
                  }}
                  pointerEvents="auto"
                  onStartShouldSetResponder={() => true}
                />
              )}
            </View>
            {pickerState && (
              <WidgetPickerModal
                visible
                onClose={closePicker}
                onSelect={(content) => {
                  handleChangeContent(pickerState.path, content);
                  closePicker();
                }}
                currentContent={pickerState.currentContent}
                additionalWidgets={additionalWidgets}
              />
            )}
            {entityPickerState && (
              <PaneEntityPickerModal
                content={entityPickerState.content}
                onSelect={(entityId) => {
                  handleChangeContent(
                    entityPickerState.path,
                    setPaneEntityId(entityPickerState.content, entityId),
                  );
                  closeEntityPicker();
                }}
                onClear={() => {
                  handleChangeContent(
                    entityPickerState.path,
                    setPaneEntityId(entityPickerState.content, undefined),
                  );
                  closeEntityPicker();
                }}
                onClose={closeEntityPicker}
              />
            )}
            {paletteState && (
              <CommandPalette
                onClose={closePalette}
                onReopen={setPaletteState}
                initialState={paletteState}
                layoutActions={{
                  presetSelect: handlePresetSelect,
                  customize: enterCustomize,
                  resetLayout: handleResetToPreset,
                  shareView: handleShareView,
                  saveCustomTree,
                  clearCustomTree,
                  toggleScreenLock: () => {
                    let nowLocked = false;
                    setIsScreenLocked((v) => {
                      nowLocked = !v;
                      return nowLocked;
                    });
                    return nowLocked;
                  },
                }}
              />
            )}
            {placement?.coordEntry && (
              <CoordinateEntryModal
                initial={placement.coordEntry}
                onApply={applyTypedCoords}
                onClose={closeCoordEntry}
              />
            )}
            <FloatingChatInput />
            <PIPPlayer minTop={70} />
            <DropZone onImported={openMissionHealth} onImportIntoHistory={openHistoryImport} />
          </View>
        </PaletteContext.Provider>
      </PlacementContext.Provider>
    </ScreenLockContext.Provider>
  );
}

type AwareScreenProps = {
  additionalWidgets?: WidgetGroup[];
  commandButtonRight?: boolean;
};

export default function AwareScreen({
  additionalWidgets,
  commandButtonRight,
}: AwareScreenProps = {}) {
  const startStream = useEntityStore((s) => s.startStream);
  const stopStream = useEntityStore((s) => s.stopStream);
  const startChatStream = useChatStore((s) => s.startStream);
  const stopChatStream = useChatStore((s) => s.stopStream);

  useEffect(() => {
    startStream();
    startChatStream();
    const releaseStreams = followAppVisibility();
    void useMissionKitStore.getState().fetch();
    return () => {
      releaseStreams();
      stopStream();
      stopChatStream();
    };
  }, [startStream, stopStream, startChatStream, stopChatStream]);

  useUpdateBanner();

  return (
    <KeyboardProvider>
      <View className="flex-1">
        <PIPProvider>
          <CameraPaneProvider isInPane={() => false}>
            <AwareContent
              additionalWidgets={additionalWidgets}
              commandButtonRight={commandButtonRight}
            />
          </CameraPaneProvider>
        </PIPProvider>
      </View>
    </KeyboardProvider>
  );
}
