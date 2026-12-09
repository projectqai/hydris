"use no memo";

import { countPanes, getStructureKey } from "@hydris/ui/layout/tree-utils";
import type { LayoutNode, PaneId } from "@hydris/ui/layout/types";
import AsyncStorage from "@react-native-async-storage/async-storage";
import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from "react";
import { runOnJS, useAnimatedStyle, useSharedValue, withTiming } from "react-native-reanimated";

import { COMPONENT_REGISTRY } from "../layouts";
import { PRESETS } from "../presets";
import { selectSwapSourceId, useMapModeStore } from "../store/map-mode-store";
import { createLayoutManager, presetBaseTree } from "./layout-manager";
import { layoutResetRef, layoutSnapshotRef } from "./layout-snapshot";

const BASE_COMPONENT_IDS = new Set(Object.keys(COMPONENT_REGISTRY));

const FADE_OUT_MS = 70;
const FADE_IN_MS = 100;

function hasMapContent(node: LayoutNode): boolean {
  if (node.type === "pane") {
    return node.content.type === "component" && node.content.componentId === "mapPane";
  }

  return hasMapContent(node.first) || hasMapContent(node.second);
}

function layoutLinkPending() {
  if (process.env.EXPO_OS !== "web" || typeof window === "undefined") return false;

  return new URL(window.location.href).searchParams.has("layout");
}

export function useLayoutManager(additionalComponentIds?: string[]) {
  const validIds = useMemo(() => {
    if (!additionalComponentIds?.length) return BASE_COMPONENT_IDS;

    const ids = new Set(BASE_COMPONENT_IDS);

    for (const id of additionalComponentIds) ids.add(id);

    return ids;
  }, [additionalComponentIds]);

  const opacity = useSharedValue(1);

  const [manager] = useState(() =>
    createLayoutManager(AsyncStorage, {
      out: (onFinished) => {
        opacity.set(
          withTiming(0, { duration: FADE_OUT_MS }, (finished) => {
            if (finished) runOnJS(onFinished)();
          }),
        );
      },
      in: () => opacity.set(withTiming(1, { duration: FADE_IN_MS })),
    }),
  );

  const { activePresetId, tree: layoutTree } = useSyncExternalStore(
    manager.subscribe,
    manager.getState,
  );

  const handleSwapStart = useCallback((id: PaneId) => {
    useMapModeStore.getState().toggleSwapSource(id);
  }, []);

  const handleSwapTarget = useCallback(
    (targetId: PaneId) => {
      const modes = useMapModeStore.getState();
      const swapSourceId = selectSwapSourceId(modes);

      if (!swapSourceId || swapSourceId === targetId) return;

      manager.swapPanes(swapSourceId, targetId);
      modes.clearSwapSource();
    },
    [manager],
  );

  const activePreset = PRESETS.find((p) => p.id === activePresetId);

  const isLayoutModified = useMemo(() => {
    if (!activePreset) return false;

    return getStructureKey(layoutTree) !== getStructureKey(presetBaseTree(activePreset, validIds));
  }, [layoutTree, activePreset, validIds]);

  const handleResetToPreset = useCallback(
    () => manager.resetToPreset(validIds),
    [manager, validIds],
  );

  const totalPanes = useMemo(() => countPanes(layoutTree), [layoutTree]);
  const mapVisible = useMemo(() => hasMapContent(layoutTree), [layoutTree]);
  const layoutOpacity = useAnimatedStyle(() => ({ opacity: opacity.get() }));

  useEffect(() => manager.mount(validIds, { layoutLinkPending: layoutLinkPending() }), []);

  layoutResetRef.current = manager.reset;

  layoutSnapshotRef.current = {
    activePresetId,
    tree: layoutTree,
    isModified: isLayoutModified,
    customTrees: manager.getCustomTrees(),
  };

  return {
    activePresetId,
    layoutTree,
    totalPanes,
    mapVisible,
    isLayoutModified,
    layoutOpacity,
    handlePresetSelect: manager.selectPreset,
    handleSplit: manager.split,
    handleRemove: manager.remove,
    handleSwapStart,
    handleSwapTarget,
    handleResetToPreset,
    handleChangeContent: manager.changeContent,
    handleRatioChange: manager.changeRatio,
    handleOpenTimeline: manager.openTimeline,
    applyExternalLayout: manager.applyExternalLayout,
    saveCustomTree: manager.saveCustomTree,
    clearCustomTree: manager.clearCustomTree,
  };
}
