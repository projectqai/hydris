import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import type { ComponentProps } from "react";
import { Pressable, View } from "react-native";
import { expect, fn, userEvent } from "storybook/test";

import { MediaFrame } from "./media-frame";
import { OVERLAY_CHIP_PRESSABLE, OverlayChip } from "./overlay-chip";

type OverlayChipPropsAndCustomArgs = ComponentProps<typeof OverlayChip> & { onPress: () => void };

const meta = {
  title: "UI/Media/OverlayChip",
  component: OverlayChip,
  args: { children: "Live", onPress: fn() },
  argTypes: { children: { control: "text" }, onPress: { control: false } },
  decorators: [
    (Story) => (
      <View className="w-80">
        <MediaFrame>
          <View className="absolute bottom-2 left-2 flex-row">
            <Story />
          </View>
        </MediaFrame>
      </View>
    ),
  ],
} satisfies Meta<OverlayChipPropsAndCustomArgs>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Live")).toBeVisible();
  },
};

export const Destructive: Story = {
  args: { variant: "destructive", children: "2.0s" },
};

export const InPressable: Story = {
  args: { children: "Synced · 140 ms" },
  decorators: [
    (Story, { args }) => (
      <Pressable
        onPress={args.onPress}
        accessibilityRole="button"
        className={OVERLAY_CHIP_PRESSABLE}
      >
        <Story />
      </Pressable>
    ),
  ],
  play: async ({ args, canvas }) => {
    await userEvent.click(canvas.getByRole("button", { name: "Synced · 140 ms" }));
    await expect(args.onPress).toHaveBeenCalledOnce();
  },
};

export const InPressableHovered: Story = {
  args: InPressable.args,
  decorators: InPressable.decorators,
  globals: { pseudo: { hover: true } },
};
