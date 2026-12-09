import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("expo-clipboard", () => ({}));
vi.mock("expo-constants", () => ({
  default: { expoConfig: { extra: { SCHEME: "hydris" } } },
}));
vi.mock("expo-router", () => ({
  useLocalSearchParams: vi.fn(),
  useRouter: vi.fn(),
}));
vi.mock("react-native", () => ({ Share: { share: vi.fn() } }));

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { success: vi.fn() } }));

import { useLocalSearchParams, useRouter } from "expo-router";
import { Share } from "react-native";

import {
  buildShareViewUrl,
  type BuildShareViewUrlDeps,
  copyShareableLink,
  ENTITY_NAV_PARAMS,
  useUrlParams,
} from "./use-url-params";

type RouterApi = ReturnType<typeof useRouter>;

// This fake keeps the route params the way expo-router does. setParams merges into the current params
// (SET_PARAMS in its BaseRouter), and a key set to undefined leaves the URL.
function fakeRoute(initial: Record<string, string>) {
  const current = { ...initial };

  const setParams: RouterApi["setParams"] = (params) => {
    for (const [key, value] of Object.entries({ ...params })) {
      if (value === undefined) delete current[key];
      else current[key] = String(value);
    }
  };

  vi.mocked(useLocalSearchParams).mockImplementation(() => ({ ...current }));
  // SAFETY: useUrlParams only calls setParams on the router.
  vi.mocked(useRouter).mockReturnValue({ setParams } as RouterApi);

  return { url: () => ({ ...current }) };
}

describe("useUrlParams", () => {
  // Both calls come from one render, as the deep link's queued frame callbacks do.
  it("clears keys without restoring one an earlier call cleared", () => {
    const route = fakeRoute({ entityId: "e1", lat: "1", layout: "watch" });
    const { clearParams } = useUrlParams();

    clearParams(["layout"]);
    clearParams(ENTITY_NAV_PARAMS);

    expect(route.url()).toEqual({});
  });
});

const deps: BuildShareViewUrlDeps = {
  getSelectedEntityId: () => null,
  getMapView: () => ({ lat: 1, lng: 2, zoom: 3 }),
  getTab: () => undefined,
  getLayoutSnapshot: () => ({ activePresetId: "preset-1", tree: { type: "pane" } }),
  getOverlayState: () => ({}),
  getDefaultOverlays: () => ({}),
  getHiddenLayers: () => ({}),
  getLayerOpacity: () => ({}),
  getLayer: () => "satellite",
  getListMode: () => "tracks",
  getDetailTab: () => "overview",
};

describe("buildShareViewUrl", () => {
  it("encodes a default view to a byte-identical URL", () => {
    expect(buildShareViewUrl(deps)).toBe(
      "hydris://aware?lat=1&lng=2&zoom=3&layout=eyJwIjoicHJlc2V0LTEiLCJ0Ijp7InR5cGUiOiJwYW5lIn19",
    );
  });
});

describe("copyShareableLink", () => {
  afterEach(() => {
    vi.unstubAllEnvs();
  });

  it("shares the link as the message on a device", async () => {
    vi.stubEnv("EXPO_OS", "android");

    await copyShareableLink("hydris://aware?lat=1&lng=2");

    expect(Share.share).toHaveBeenCalledWith({ message: "hydris://aware?lat=1&lng=2" });
  });
});
