import { countPanes, getStructureKey } from "@hydris/ui/layout/tree-utils";
import type { LayoutNode, SplitLayout } from "@hydris/ui/layout/types";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

vi.mock("../../../lib/api/world-client", () => ({ worldClient: {} }));

import { STORAGE_KEY } from "../constants";
import { PRESETS } from "../presets";
import { useMissionKitStore } from "../store/mission-kit-store";
import { createLayoutManager, type LayoutFade, type LayoutStorage } from "./layout-manager";

const VALID_IDS = new Set(["mapPane", "entityList", "entityDetails", "alerts", "scrubber"]);

// the fade's length does not matter here, only that it takes time and a newer fade cancels it
const FADE_MS = 80;

const storage = new Map<string, string>();

const layoutStorage: LayoutStorage = {
  getItem: async (key) => storage.get(key) ?? null,
  setItem: async (key, value) => {
    storage.set(key, value);
  },
};

// a seed may hold a split with its children missing, which fails validation
type Seed = {
  activePresetId: string;
  customTrees: Record<string, LayoutNode | Partial<SplitLayout>>;
};

type Saved = { activePresetId: string; customTrees: Record<string, LayoutNode> };

function presetRoot(id: string): LayoutNode {
  const preset = PRESETS.find((p) => p.id === id);

  if (!preset) throw new Error(`no preset ${id}`);

  return structuredClone(preset.root);
}

const structure = (id: string) => getStructureKey(presetRoot(id));

const ratio = (tree: LayoutNode) => (tree.type === "split" ? tree.ratio : null);

function readSaved(): Saved | null {
  const raw = storage.get(STORAGE_KEY);

  return raw ? JSON.parse(raw) : null;
}

function timedFade() {
  let opacity = 1;
  let running: ReturnType<typeof setTimeout> | null = null;

  const run = (target: number, onFinished?: () => void) => {
    if (running) clearTimeout(running);

    running = setTimeout(() => {
      running = null;
      opacity = target;
      onFinished?.();
    }, FADE_MS);
  };

  const fade: LayoutFade = { out: (onFinished) => run(0, onFinished), in: () => run(1) };

  return { fade, opacity: () => opacity };
}

async function mount(seed?: Seed) {
  if (seed) storage.set(STORAGE_KEY, JSON.stringify(seed));

  const { fade, opacity } = timedFade();
  const manager = createLayoutManager(layoutStorage, fade);
  onTestFinished(manager.mount(VALID_IDS, { layoutLinkPending: false }));
  await settle();

  return { manager, opacity, shown: () => manager.getState().tree };
}

const settle = () => vi.runAllTimersAsync();

function splitRoot(presetId: string) {
  const root = presetRoot(presetId);

  if (root.type !== "split") throw new Error(`${presetId} changed shape`);

  return root;
}

// watch has no timeline
const watchAtRatio: LayoutNode = { ...splitRoot("watch"), ratio: 0.3 };

const reviewCollapsed: LayoutNode = { ...splitRoot("review"), ratio: 0.94 };

const invalidWatch: Seed = {
  activePresetId: "watch",
  customTrees: { watch: { type: "split", direction: "horizontal" } },
};

beforeEach(() => {
  vi.useFakeTimers();
  storage.clear();
  useMissionKitStore.setState({ layouts: {} });
});

afterEach(() => {
  vi.useRealTimers();
});

describe("switching presets", () => {
  it("keeps the saved layout of a preset that a second switch skipped during the fade", async () => {
    const { manager, shown } = await mount({
      activePresetId: "inspect",
      customTrees: { inspect: presetRoot("inspect"), watch: watchAtRatio },
    });

    manager.selectPreset("watch");
    manager.selectPreset("review");
    await settle();

    expect(getStructureKey(shown())).toBe(structure("review"));
    expect(readSaved()?.customTrees.watch).toEqual(watchAtRatio);
  });

  it("shows the latest preset's layout when a switch lands during the fade", async () => {
    const { manager, shown, opacity } = await mount({
      activePresetId: "inspect",
      customTrees: { survey: watchAtRatio },
    });

    manager.selectPreset("watch");
    manager.selectPreset("survey");
    await settle();

    expect(manager.getState().activePresetId).toBe("survey");
    expect(shown()).toEqual(watchAtRatio);
    expect(opacity()).toBe(1);
  });

  it("fades in a switch made right after the previous fade-out", async () => {
    const { manager, shown, opacity } = await mount();

    manager.selectPreset("watch");
    await vi.advanceTimersByTimeAsync(FADE_MS);

    expect(getStructureKey(shown())).toBe(structure("watch"));

    manager.selectPreset("review");
    await settle();

    expect(manager.getState().activePresetId).toBe("review");
    expect(getStructureKey(shown())).toBe(structure("review"));
    expect(opacity()).toBe(1);
  });

  it("shows the preset's base layout when reset during the switch to it", async () => {
    const { manager, shown } = await mount({
      activePresetId: "inspect",
      customTrees: { watch: watchAtRatio },
    });

    manager.selectPreset("watch");
    manager.resetToPreset(VALID_IDS);
    await settle();

    expect(manager.getState().activePresetId).toBe("watch");
    expect(shown()).toEqual(presetRoot("watch"));
  });
});

describe("mission kit layouts", () => {
  it("applies a later mission kit layout over an invalid saved one", async () => {
    const { manager, shown } = await mount(invalidWatch);

    expect(getStructureKey(shown())).toBe(structure("watch"));

    useMissionKitStore.setState({
      layouts: { watch: { name: "Watch", tree: presetRoot("review") } },
    });

    expect(manager.getState().activePresetId).toBe("watch");
    expect(getStructureKey(shown())).toBe(structure("review"));
  });

  it("opens the mission kit layout when the saved one is invalid", async () => {
    useMissionKitStore.setState({
      layouts: { watch: { name: "Watch", tree: presetRoot("review") } },
    });

    const { manager, shown } = await mount(invalidWatch);

    expect(manager.getState().activePresetId).toBe("watch");
    expect(getStructureKey(shown())).toBe(structure("review"));
  });

  it("saves an edit made after a mission kit layout arrived", async () => {
    const { manager } = await mount({
      activePresetId: "watch",
      customTrees: { watch: presetRoot("watch") },
    });

    useMissionKitStore.setState({
      layouts: { survey: { name: "Survey", tree: presetRoot("survey") } },
    });
    manager.split(["first"], "vertical");
    await settle();

    const watch = readSaved()?.customTrees.watch;

    expect(watch && countPanes(watch)).toBe(countPanes(presetRoot("watch")) + 1);
  });
});

describe("opening the timeline", () => {
  it("opens a collapsed timeline to its share", async () => {
    const { manager, shown } = await mount({
      activePresetId: "review",
      customTrees: { review: reviewCollapsed },
    });

    expect(ratio(shown())).toBe(0.94);

    manager.openTimeline();

    expect(ratio(shown())).toBe(0.7);
  });

  it("leaves a sized timeline as sized", async () => {
    const { manager, shown } = await mount({ activePresetId: "review", customTrees: {} });

    manager.changeRatio([], 0.55);
    manager.openTimeline();
    await settle();

    expect(ratio(shown())).toBe(0.55);
  });

  it("opens it in Review from a layout without it, and keeps that layout", async () => {
    const { manager, shown } = await mount({
      activePresetId: "watch",
      customTrees: { watch: watchAtRatio },
    });

    expect(ratio(shown())).toBe(0.3);

    manager.openTimeline();
    await settle();

    expect(manager.getState().activePresetId).toBe("review");
    expect(getStructureKey(shown())).toBe(structure("review"));
    expect(ratio(shown())).toBe(0.7);
    expect(readSaved()?.customTrees.watch).toEqual(watchAtRatio);
  });
});
