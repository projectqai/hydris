import { MetricKind, MetricUnit } from "@projectqai/proto/metrics";
import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { expect } from "storybook/test";

import { ago, STORY_NOW } from "../../../storybook/clock";
import { entity, metric } from "../../../storybook/entities";
import { rewindTo, seed, seedEntities } from "../../../storybook/seed";
import { useSelectionStore } from "../store/selection-store";
import { VitalWidget } from "./vital-widget";

function medic(heartRate: number, measuredAt = ago(120)) {
  return entity("vit-1", {
    label: "Medic 2",
    metric: {
      metrics: [
        metric(MetricKind.MetricKindHeartRate, MetricUnit.MetricUnitBeatsPerMinute, heartRate, {
          measuredAt,
        }),
        metric(MetricKind.MetricKindOxygenSaturation, MetricUnit.MetricUnitPercent, 97, {
          measuredAt,
        }),
      ],
    },
  });
}

const meta = {
  title: "Core/Aware/Widgets/VitalWidget",
  component: VitalWidget,
  tags: ["!autodocs"],
  beforeEach: [
    () => seedEntities([medic(72)]),
    () => seed(useSelectionStore, { selectedEntityId: "vit-1" }),
  ],
  decorators: [
    (Story) => (
      <View className="native:flex-1 h-72 w-72">
        <Story />
      </View>
    ),
  ],
} satisfies Meta<typeof VitalWidget>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvas }) => {
    await expect(await canvas.findByText("72")).toHaveTextContent("72 bpm");
    await expect(canvas.queryByText("Recorded")).toBeNull();
  },
};

export const Rewound: Story = {
  beforeEach: () => rewindTo([medic(118, ago(660))], STORY_NOW - 600_000),
  play: async ({ canvas }) => {
    await expect(await canvas.findByText("118")).toHaveTextContent("118 bpm");
    await expect(canvas.getByText("Recorded")).toBeVisible();
  },
};
