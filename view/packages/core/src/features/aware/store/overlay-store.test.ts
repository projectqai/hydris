import { beforeEach, describe, expect, it, vi } from "vitest";
import { createJSONStorage } from "zustand/middleware";

import { DEFAULT_OVERLAYS, useOverlayStore } from "./overlay-store";

const storage = new Map<string, string>();
const persistStorage = createJSONStorage(() => ({
  getItem: async (key: string) => storage.get(key) ?? null,
  setItem: async (key: string, value: string) => {
    storage.set(key, value);
  },
  removeItem: async (key: string) => {
    storage.delete(key);
  },
}));

async function reloadOverlayStore() {
  vi.resetModules();
  const { useOverlayStore: reloaded } = await import("./overlay-store");
  reloaded.persist.setOptions({ storage: persistStorage });
  await reloaded.persist.rehydrate();

  return reloaded;
}

describe("overlay toggle isolation", () => {
  beforeEach(() => {
    storage.clear();
    useOverlayStore.persist.setOptions({ storage: persistStorage });
    useOverlayStore.setState(useOverlayStore.getInitialState(), true);
  });

  it("toggling one track affiliation does not affect others", () => {
    useOverlayStore.getState().toggle("tracks", "blue");

    const { tracks } = useOverlayStore.getState();
    expect(tracks.blue).toBe(false);
    expect(tracks.red).toBe(true);
    expect(tracks.neutral).toBe(true);
    expect(tracks.unknown).toBe(true);
    expect(tracks.unclassified).toBe(true);
  });

  it("toggling visualization does not affect tracks or sensors", () => {
    useOverlayStore.getState().toggle("visualization", "detections");

    const state = useOverlayStore.getState();
    expect(state.visualization.detections).toBe(!DEFAULT_OVERLAYS.visualization.detections);
    expect(state.tracks).toEqual(DEFAULT_OVERLAYS.tracks);
    expect(state.sensors).toEqual(DEFAULT_OVERLAYS.sensors);
  });

  it("retains the MGRS overlay selection across store reloads", async () => {
    useOverlayStore.getState().toggle("visualization", "mgrsGrid");

    const enabled = await reloadOverlayStore();

    expect(enabled.getState().visualization.mgrsGrid).toBe(true);

    enabled.getState().toggle("visualization", "mgrsGrid");

    const disabled = await reloadOverlayStore();

    expect(disabled.getState().visualization.mgrsGrid).toBe(false);
  });

  it("double toggle restores original state", () => {
    const { toggle } = useOverlayStore.getState();
    toggle("tracks", "red");
    toggle("tracks", "red");

    expect(useOverlayStore.getState().tracks.red).toBe(true);
  });
});

describe("overlay defaults", () => {
  it("shows detections by default", () => {
    expect(DEFAULT_OVERLAYS.visualization.detections).toBe(true);
  });
});
