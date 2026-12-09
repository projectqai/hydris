import AsyncStorage from "@react-native-async-storage/async-storage";
import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { Text } from "react-native";
import { expect, screen } from "storybook/test";

import { seed } from "../../../storybook/seed";
import { PRESETS } from "../presets";
import { useMissionKitStore } from "../store/mission-kit-store";
import { useLayoutManager } from "./use-layout-manager";

const inspect = PRESETS.find((preset) => preset.id === "inspect")!;

function LayoutManagerHarness() {
  const { isLayoutModified } = useLayoutManager();

  return <Text className="text-foreground">{isLayoutModified ? "Modified" : "Unmodified"}</Text>;
}

const meta = {
  title: "Core/Aware/useLayoutManager",
  component: LayoutManagerHarness,
  tags: ["!autodocs"],
  beforeEach: async () => {
    await AsyncStorage.clear();
  },
} satisfies Meta<typeof LayoutManagerHarness>;

export default meta;

type Story = StoryObj<typeof meta>;

export const MissionKitLayoutWithAnUnknownWidgetIsUnmodified: Story = {
  beforeEach: () => {
    seed(useMissionKitStore, {
      layouts: {
        [inspect.id]: {
          name: inspect.name,
          tree: {
            type: "split",
            direction: "horizontal",
            ratio: 0.3,
            first: {
              type: "pane",
              id: "a",
              content: { type: "component", componentId: "entityList" },
            },
            second: {
              type: "pane",
              id: "b",
              content: { type: "component", componentId: "retiredWidget" },
            },
          },
        },
      },
    });
  },
  play: async () => {
    await expect(await screen.findByText("Unmodified")).toBeVisible();
  },
};
