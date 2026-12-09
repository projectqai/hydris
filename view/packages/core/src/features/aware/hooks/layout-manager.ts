import { COLLAPSED_ABOVE, COLLAPSED_BELOW } from "@hydris/ui/layout/constants";
import {
  cloneTree,
  getNextPaneId,
  getNodeAtPath,
  getStructureKey,
  replaceAtPath,
  swapPaneIds,
  validateLayoutNode,
} from "@hydris/ui/layout/tree-utils";
import type {
  LayoutNode,
  NodePath,
  PaneContent,
  PaneId,
  PathStep,
  Preset,
  SplitLayout,
} from "@hydris/ui/layout/types";

import { PERSIST_DEBOUNCE_MS, STORAGE_KEY } from "../constants";
import { PRESETS, TIMELINE_OPEN_SHARE } from "../presets";
import { useMissionKitStore } from "../store/mission-kit-store";
import { layoutApplyMissionKitRef } from "./layout-snapshot";

const TIMELINE_PRESET_ID = "review";

function findTimeline(
  node: LayoutNode,
  path: NodePath = [],
): { path: NodePath; side: PathStep; split: SplitLayout } | null {
  if (node.type === "pane") return null;

  for (const side of ["first", "second"] as const) {
    const child = node[side];

    if (
      child.type === "pane" &&
      child.content.type === "component" &&
      child.content.componentId === "scrubber"
    ) {
      return { path, side, split: node };
    }

    const found = findTimeline(child, [...path, side]);

    if (found) return found;
  }

  return null;
}

// a collapsed timeline opens to its share; a sized one, or none, stays as it is
function openTimeline(tree: LayoutNode): LayoutNode {
  const at = findTimeline(tree);

  if (!at) return tree;

  const { path, side, split } = at;

  const collapsed =
    side === "second" ? split.ratio > COLLAPSED_ABOVE : split.ratio < COLLAPSED_BELOW;

  if (!collapsed) return tree;

  const ratio = side === "second" ? 1 - TIMELINE_OPEN_SHARE : TIMELINE_OPEN_SHARE;

  return replaceAtPath(tree, path, { ...split, ratio });
}

export function presetBaseTree(preset: Preset, validIds: Set<string>): LayoutNode {
  const missionKit = useMissionKitStore.getState().layouts[preset.id];
  const base = missionKit ? validateLayoutNode(missionKit.tree, validIds) : null;

  return cloneTree(base ?? preset.root);
}

type LayoutSwitch =
  | { phase: "idle" }
  | { phase: "fadingOut"; tree: LayoutNode; persistOnceEdited: boolean }
  | { phase: "fadingIn" };

const IDLE: LayoutSwitch = { phase: "idle" };

function screenShowsPreviousPreset(layoutSwitch: LayoutSwitch) {
  return layoutSwitch.phase === "fadingOut";
}

type ShowOptions = {
  fade: boolean;
  persistOnceEdited: boolean;
};

export type LayoutState = { activePresetId: string; tree: LayoutNode };

export type LayoutStorage = {
  getItem: (key: string) => Promise<string | null>;
  setItem: (key: string, value: string) => Promise<void>;
};

export type LayoutFade = {
  out: (onFinished: () => void) => void;
  in: () => void;
};

type MissionKitLayouts = Record<string, { tree: unknown }>;

export function createLayoutManager(storage: LayoutStorage, fade: LayoutFade) {
  let state: LayoutState = { activePresetId: "inspect", tree: cloneTree(PRESETS[0]!.root) };
  let customTrees: Record<string, LayoutNode> = {};
  let structureKey = getStructureKey(PRESETS[0]!.root);
  let layoutSwitch: LayoutSwitch = IDLE;
  let externalTree: LayoutNode | null = null;
  let persistTimer: ReturnType<typeof setTimeout> | null = null;
  const listeners = new Set<() => void>();

  function saveToStorage(activePresetId: string) {
    void storage.setItem(STORAGE_KEY, JSON.stringify({ activePresetId, customTrees }));
  }

  function persistEdit() {
    if (persistTimer) clearTimeout(persistTimer);

    if (screenShowsPreviousPreset(layoutSwitch) || state.tree === externalTree) return;

    const { activePresetId } = state;
    customTrees[activePresetId] = state.tree;
    persistTimer = setTimeout(() => saveToStorage(activePresetId), PERSIST_DEBOUNCE_MS);
  }

  // one update persists and notifies once, like one render and its effects
  function update(change: () => void) {
    const before = state;
    change();

    if (state.tree === before.tree && state.activePresetId === before.activePresetId) return;

    persistEdit();

    for (const listener of listeners) listener();
  }

  function setTree(tree: LayoutNode) {
    if (tree !== state.tree) state = { ...state, tree };
  }

  function setActivePresetId(activePresetId: string) {
    if (activePresetId !== state.activePresetId) state = { ...state, activePresetId };
  }

  function editTree(edit: (tree: LayoutNode) => LayoutNode) {
    update(() => {
      const next = edit(state.tree);

      if (next === state.tree) return;

      structureKey = getStructureKey(next);
      setTree(next);
    });
  }

  function commitTree(tree: LayoutNode, persistOnceEdited: boolean) {
    externalTree = persistOnceEdited ? tree : null;
    structureKey = getStructureKey(tree);
    setTree(tree);
  }

  function finishFadeOut() {
    update(() => {
      const current = layoutSwitch;

      if (current.phase !== "fadingOut") return;

      const fadingIn: LayoutSwitch = { phase: "fadingIn" };
      layoutSwitch = fadingIn;
      commitTree(current.tree, current.persistOnceEdited);
      requestAnimationFrame(() => {
        requestAnimationFrame(() => {
          // a newer switch is fading the opacity out, and fading in now would cancel that fade-out
          if (layoutSwitch !== fadingIn) return;

          layoutSwitch = IDLE;
          fade.in();
        });
      });
    });
  }

  function showTree(tree: LayoutNode, { fade: withFade, persistOnceEdited }: ShowOptions) {
    const showsPrevious = screenShowsPreviousPreset(layoutSwitch);

    if (!showsPrevious && (!withFade || getStructureKey(tree) === structureKey)) {
      commitTree(tree, persistOnceEdited);

      return;
    }

    layoutSwitch = { phase: "fadingOut", tree, persistOnceEdited };

    if (!withFade) return;

    fade.out(finishFadeOut);
  }

  function selectPreset(id: string, prepare: (tree: LayoutNode) => LayoutNode = (tree) => tree) {
    const preset = PRESETS.find((p) => p.id === id);

    if (!preset) return;

    if (!screenShowsPreviousPreset(layoutSwitch)) {
      customTrees[state.activePresetId] = state.tree;
    }

    setActivePresetId(id);
    const saved = customTrees[id];
    const tree = prepare(cloneTree(saved ?? preset.root));
    showTree(tree, { fade: true, persistOnceEdited: false });
  }

  function applyMissionKit(layouts: MissionKitLayouts, validIds: Set<string>) {
    if (Object.keys(layouts).length === 0) return;

    let updated = false;

    for (const [presetId, layout] of Object.entries(layouts)) {
      if (!PRESETS.some((p) => p.id === presetId)) continue;

      // Local layout (with the user's runtime pins and tweaks) wins on
      // reload. Only seed presets with no local copy. An explicit import
      // clears customTrees first, so it still applies in full.
      if (customTrees[presetId]) continue;

      const validated = validateLayoutNode(layout.tree, validIds);

      if (validated) {
        customTrees[presetId] = validated;
        updated = true;
      }
    }

    if (!updated) return;

    let tree = customTrees[state.activePresetId];

    // a pack without the active preset switches to its first preset, so the import shows
    if (!tree) {
      const fallbackId = PRESETS.map((p) => p.id).find((id) => customTrees[id]);

      if (fallbackId) {
        setActivePresetId(fallbackId);
        tree = customTrees[fallbackId];
      }
    }

    if (tree) showTree(tree, { fade: false, persistOnceEdited: true });
  }

  function restore(raw: string | null, validIds: Set<string>) {
    if (!raw) return;
    let parsed: unknown;

    try {
      parsed = JSON.parse(raw);
    } catch {
      return;
    }

    if (typeof parsed !== "object" || parsed === null) return;

    const saved: { activePresetId?: unknown; customTrees?: unknown } = parsed;

    update(() => {
      const preset = PRESETS.find((p) => p.id === saved.activePresetId);

      if (preset) setActivePresetId(preset.id);

      const validated: Record<string, LayoutNode> = {};

      if (typeof saved.customTrees === "object" && saved.customTrees !== null) {
        for (const [key, raw] of Object.entries(saved.customTrees)) {
          const valid = validateLayoutNode(raw, validIds);

          if (valid) validated[key] = valid;
        }

        customTrees = validated;
      }

      const tree = validated[preset?.id ?? "inspect"];

      if (tree) {
        showTree(tree, { fade: false, persistOnceEdited: false });
      } else if (preset) {
        showTree(presetBaseTree(preset, validIds), { fade: false, persistOnceEdited: true });
      }
    });
  }

  return {
    getState: () => state,
    getCustomTrees: () => customTrees,
    subscribe(listener: () => void) {
      listeners.add(listener);

      return () => listeners.delete(listener);
    },

    // a share-link layout in the URL wins on first paint: skip the saved layout and the first
    // mission kit apply. The subscription still runs, so a later import overrides the link.
    mount(validIds: Set<string>, { layoutLinkPending }: { layoutLinkPending: boolean }) {
      if (!layoutLinkPending) {
        storage
          .getItem(STORAGE_KEY)
          .then((raw) => restore(raw, validIds))
          .catch(() => {});
      }

      const apply = (layouts: MissionKitLayouts) =>
        update(() => applyMissionKit(layouts, validIds));

      if (!layoutLinkPending) apply(useMissionKitStore.getState().layouts);

      const unsub = useMissionKitStore.subscribe((missionKit) => apply(missionKit.layouts));

      layoutApplyMissionKitRef.current = () => {
        customTrees = {};
        apply(useMissionKitStore.getState().layouts);
      };

      return () => {
        if (persistTimer) clearTimeout(persistTimer);
        unsub();
        layoutApplyMissionKitRef.current = null;
      };
    },

    selectPreset: (id: string) => update(() => selectPreset(id)),

    split(path: NodePath, direction: "horizontal" | "vertical") {
      editTree((prev) => {
        const target = getNodeAtPath(prev, path);

        if (target.type !== "pane") return prev;

        const newPaneId = getNextPaneId(prev);

        const split: SplitLayout = {
          type: "split",
          direction,
          ratio: 0.5,
          first: { type: "pane", id: target.id, content: target.content },
          second: { type: "pane", id: newPaneId, content: { type: "empty" } },
        };

        return replaceAtPath(prev, path, split);
      });
    },

    remove(path: NodePath) {
      if (path.length === 0) return;

      editTree((prev) => {
        const parentPath = path.slice(0, -1);
        const removedSide = path[path.length - 1]!;
        const parent = getNodeAtPath(prev, parentPath);

        if (parent.type !== "split") return prev;

        const sibling = removedSide === "first" ? parent.second : parent.first;

        return replaceAtPath(prev, parentPath, sibling);
      });
    },

    swapPanes: (sourceId: PaneId, targetId: PaneId) =>
      editTree((prev) => swapPaneIds(prev, sourceId, targetId)),

    changeContent(path: NodePath, content: PaneContent) {
      editTree((prev) => {
        const target = getNodeAtPath(prev, path);

        if (target.type !== "pane") return prev;

        return replaceAtPath(prev, path, { type: "pane", id: target.id, content });
      });
    },

    changeRatio(path: NodePath, newRatio: number) {
      update(() => {
        const target = getNodeAtPath(state.tree, path);

        if (target.type !== "split") return;

        setTree(replaceAtPath(state.tree, path, { ...target, ratio: newRatio }));
      });
    },

    // a layout without the timeline stays as arranged, and the timeline opens in Review
    openTimeline() {
      update(() => {
        if (findTimeline(state.tree)) {
          setTree(openTimeline(state.tree));

          return;
        }

        selectPreset(TIMELINE_PRESET_ID, openTimeline);
      });
    },

    resetToPreset(validIds: Set<string>) {
      const preset = PRESETS.find((p) => p.id === state.activePresetId);

      if (!preset) return;

      update(() => {
        delete customTrees[preset.id];
        showTree(presetBaseTree(preset, validIds), { fade: false, persistOnceEdited: false });
      });
    },

    applyExternalLayout(presetId: string, tree?: LayoutNode) {
      const preset = PRESETS.find((p) => p.id === presetId);

      if (!preset) return;

      update(() => {
        setActivePresetId(presetId);
        showTree(cloneTree(tree ?? preset.root), { fade: true, persistOnceEdited: true });
      });
    },

    saveCustomTree(presetId: string, tree: LayoutNode) {
      customTrees[presetId] = tree;
      saveToStorage(state.activePresetId);
    },

    clearCustomTree(presetId: string) {
      delete customTrees[presetId];
    },

    reset() {
      update(() => {
        customTrees = {};
        const defaultPreset = PRESETS[0]!;
        setActivePresetId(defaultPreset.id);
        showTree(cloneTree(defaultPreset.root), { fade: false, persistOnceEdited: true });
      });
    },
  };
}
