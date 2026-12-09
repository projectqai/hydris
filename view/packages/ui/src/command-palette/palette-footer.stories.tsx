import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { fn } from "storybook/test";

import { ControlButton } from "../controls/control-button";
import { PaletteFooter } from "./palette-footer";

const meta = {
  title: "UI/Layout/PaletteFooter",
  component: PaletteFooter,
  args: {
    children: (
      <ControlButton
        onPress={fn()}
        label="Export"
        variant="success"
        size="lg"
        fullWidth
        labelClassName="font-mono text-xs font-semibold uppercase"
      />
    ),
  },
  argTypes: { children: { control: false } },
  decorators: [
    (Story) => (
      <View className="w-[560px]">
        <Story />
      </View>
    ),
  ],
} satisfies Meta<typeof PaletteFooter>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {};
