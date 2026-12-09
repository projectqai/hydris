import { toast } from "@hydris/ui/lib/sonner";
import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { useLocalSearchParams } from "expo-router";
import { View } from "react-native";
import { expect, fn, mocked, screen, userEvent, within } from "storybook/test";

import { buildShareViewUrl } from "../../../lib/use-url-params";
import { exactToasts } from "../../../storybook/toasts";
import { PRESETS } from "../presets";
import { useMapStore } from "../store/map-store";
import { DEFAULT_OVERLAYS, useOverlayStore } from "../store/overlay-store";
import { useDeepLink } from "./use-deep-link";

const watch = PRESETS.find((preset) => preset.id === "watch")!;

type SharedView = {
  layer?: string;
  overlays?: Record<string, Record<string, unknown>>;
  hiddenLayers?: Record<string, unknown>;
  layerOpacity?: Record<string, unknown>;
};

type SharedMapValues = {
  overlays: Record<string, Record<string, boolean>>;
  hiddenLayers: Record<string, true>;
  layerOpacity: Record<string, number>;
};

function sharedLayoutParam({
  layer = "satellite",
  overlays = DEFAULT_OVERLAYS,
  hiddenLayers = {},
  layerOpacity = {},
}: SharedView = {}): string {
  // SAFETY: the builder copies these values into the link without checking their types
  const unchecked = { overlays, hiddenLayers, layerOpacity } as SharedMapValues;

  const url = buildShareViewUrl({
    getSelectedEntityId: () => null,
    getMapView: () => ({ lat: 52.41, lng: -1.73, zoom: 11 }),
    getTab: () => undefined,
    getLayoutSnapshot: () => ({ activePresetId: watch.id, tree: watch.root }),
    getDefaultOverlays: () => DEFAULT_OVERLAYS,
    getOverlayState: () => unchecked.overlays,
    getHiddenLayers: () => unchecked.hiddenLayers,
    getLayerOpacity: () => unchecked.layerOpacity,
    getLayer: () => layer,
    getListMode: () => "tracks",
    getDetailTab: () => "overview",
  });

  const layout = url && new URL(url).searchParams.get("layout");

  if (!layout) throw new Error("the share link carries no layout");

  return layout;
}

function DeepLinkHarness({ openPalette }: { openPalette: () => void }) {
  useDeepLink(true, { applyExternalLayout: () => {}, openPalette });

  return <View />;
}

const meta = {
  title: "Core/Aware/useDeepLink",
  component: DeepLinkHarness,
  tags: ["!autodocs"],
  args: { openPalette: fn() },
  beforeEach: () => {
    mocked(useLocalSearchParams).mockReturnValue({ layout: sharedLayoutParam() });

    return () => toast.dismiss("shared-layout");
  },
} satisfies Meta<typeof DeepLinkHarness>;

export default meta;

type Story = StoryObj<typeof meta>;

export const SaveKeepsTheSharedLayoutToast: Story = {
  play: async ({ args }) => {
    const shared = (await screen.findByText("Shared layout applied")).closest(
      "[data-sonner-toast]",
    );

    if (!(shared instanceof HTMLElement)) throw new Error("no shared layout toast");

    await userEvent.click(within(shared).getByRole("button", { name: "Save" }));
    await expect(args.openPalette).toHaveBeenCalledOnce();
    await expect(await exactToasts(1)).toEqual([expect.stringContaining("Shared layout applied")]);
  },
};

export const LinkWithUnknownMapLayerKeepsTheCurrentOne: Story = {
  beforeEach: () => {
    useMapStore.getState().setLayer("street");
    mocked(useLocalSearchParams).mockReturnValue({
      layout: sharedLayoutParam({ layer: "terrain" }),
    });
  },
  play: async () => {
    await screen.findByText("Shared layout applied");
    await expect(useMapStore.getState().layer).toBe("street");
  },
};

export const LinkWithMalformedMapValuesKeepsTheValidOnes: Story = {
  beforeEach: () => {
    mocked(useLocalSearchParams).mockReturnValue({
      layout: sharedLayoutParam({
        overlays: {
          ...DEFAULT_OVERLAYS,
          tracks: { ...DEFAULT_OVERLAYS.tracks, red: false, blue: "off" },
        },
        hiddenLayers: { radar: true, weather: "yes" },
        layerOpacity: { radar: 0.4, weather: "full" },
      }),
    });
  },
  play: async () => {
    await screen.findByText("Shared layout applied");

    const overlays = useOverlayStore.getState();

    await expect(overlays.tracks).toEqual({ ...DEFAULT_OVERLAYS.tracks, red: false });
    await expect(overlays.hiddenLayers).toEqual({ radar: true });
    await expect(overlays.layerOpacity).toEqual({ radar: 0.4 });
  },
};
