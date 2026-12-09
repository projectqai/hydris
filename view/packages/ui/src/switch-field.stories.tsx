import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import type { ComponentProps } from "react";
import { View } from "react-native";
import { useArgs } from "storybook/preview-api";
import { expect, fn, userEvent } from "storybook/test";

import { SwitchField } from "./switch-field";

const meta = {
  title: "UI/Controls/SwitchField",
  component: SwitchField,
  args: {
    title: "Sound",
    description: "Play a tone when something changes",
    value: false,
    onValueChange: fn(),
  },
  render: function Render(args) {
    const [, updateArgs] = useArgs<ComponentProps<typeof SwitchField>>();

    return (
      <SwitchField
        {...args}
        onValueChange={(value) => {
          args.onValueChange(value);
          updateArgs({ value });
        }}
      />
    );
  },
  parameters: { layout: "centered" },
  decorators: [
    (Story) => (
      <View className="w-[480px]">
        <Story />
      </View>
    ),
  ],
} satisfies Meta<typeof SwitchField>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ args, canvas }) => {
    await userEvent.click(canvas.getByRole("switch", { name: "Sound" }));
    await expect(args.onValueChange).toHaveBeenCalledOnce();
    await expect(args.onValueChange).toHaveBeenCalledWith(true);
  },
};

export const ReadOnly: Story = {
  args: { readOnly: true },
  play: async ({ args, canvas }) => {
    await userEvent.click(canvas.getByRole("switch", { name: "Sound" }));
    await expect(args.onValueChange).not.toHaveBeenCalled();
  },
};
