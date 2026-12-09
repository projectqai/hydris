import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { expect, waitFor, within } from "storybook/test";

import { EmbedPane } from "./embed-pane";

function shownPage(frame: HTMLElement) {
  const page = frame instanceof HTMLIFrameElement ? frame.contentDocument?.body : undefined;

  if (!page) throw new Error("the pane shows no page");

  return page;
}

const meta = {
  title: "Core/Aware/Layout/EmbedPane",
  component: EmbedPane,
  args: { url: "/fixtures/camera-frame.jpg" },
  decorators: [
    (Story) => (
      <View className="h-56 w-80">
        <Story />
      </View>
    ),
  ],
} satisfies Meta<typeof EmbedPane>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvas }) => {
    await waitFor(() => expect(canvas.queryByText("Connecting…")).toBeNull(), { timeout: 5000 });

    const page = shownPage(canvas.getByTitle("Embedded content"));

    await expect(within(page).getByRole("img")).toBeVisible();
  },
};
