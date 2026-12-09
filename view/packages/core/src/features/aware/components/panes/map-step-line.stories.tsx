import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { expect } from "storybook/test";

import { entity } from "../../../../storybook/entities";
import { coreProviders } from "../../../../storybook/providers";
import { seed } from "../../../../storybook/seed";
import { useMapEngineStore } from "../../store/map-engine-store";
import { useMapModeStore } from "../../store/map-mode-store";
import { useMapStore } from "../../store/map-store";
import { MapStepLine } from "./map-step-line";

const meta = {
  title: "Core/Aware/Panes/MapStepLine",
  component: MapStepLine,
  tags: ["!autodocs"],
  decorators: [
    (Story) => (
      <View className="relative h-40 w-96 bg-black/20">
        <Story />
      </View>
    ),
  ],
} satisfies Meta<typeof MapStepLine>;

export default meta;

type Story = StoryObj<typeof meta>;

const placing = () =>
  seed(useMapModeStore, {
    mode: {
      kind: "placement",
      id: 1,
      entity: entity("relay-1"),
      onConfirm: undefined,
      cameraBefore: { lat: 52.52, lng: 13.4, zoom: 11 },
      coordEntry: null,
      pendingAltitude: null,
      confirming: false,
    },
  });

export const Default: Story = {
  decorators: [coreProviders()],
  beforeEach: placing,
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Pan the map, then Confirm")).toBeVisible();
  },
};

export const StreetLayer: Story = {
  decorators: [coreProviders()],
  beforeEach: [placing, () => seed(useMapStore, { layer: "street" })],
};

export const LongStepInNarrowPane: Story = {
  decorators: [
    coreProviders(),
    (Story) => (
      <View className="relative h-40 w-60">
        <Story />
      </View>
    ),
  ],
  beforeEach: [
    () =>
      seed(useMapModeStore, {
        mode: {
          kind: "edit",
          shape: { id: "shape-1", kind: "freeform", points: [] },
          history: [],
        },
      }),
    () => seed(useMapEngineStore, { pointerType: "touch" }),
  ],
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Drag a handle or hold a segment to add a point")).toBeVisible();
  },
};
