import { center } from "@hydris/ui/storybook/pointer";
import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { expect, mocked, userEvent, waitFor } from "storybook/test";

import { worldClient } from "../../../../lib/api/world-client";
import { entity } from "../../../../storybook/entities";
import { coreProviders } from "../../../../storybook/providers";
import { acceptPushes } from "../../../../storybook/requests";
import { seedEntities } from "../../../../storybook/seed";
import { ManualControlOverlay } from "./manual-control-overlay";

const ptz = entity("ptz-1", { label: "Gate PTZ", manualControl: {} });

function pannedPushes() {
  return mocked(worldClient.push).mock.calls.filter(
    ([request]) => request.changes?.[0]?.targetManualControl?.input?.[0]?.axes?.pan,
  ).length;
}

const meta = {
  title: "Core/Aware/VideoStream/ManualControlOverlay",
  component: ManualControlOverlay,
  tags: ["!autodocs"],
  args: {
    camera: ptz,
    children: <View role="img" aria-label="Camera feed" className="h-full w-full bg-black" />,
  },
  argTypes: { camera: { control: false }, children: { control: false } },
  beforeEach: [() => seedEntities([ptz], { stream: { kind: "connected" } }), acceptPushes],
  decorators: [
    (Story) => (
      <View className="h-[200px] w-[300px]">
        <Story />
      </View>
    ),
    coreProviders(),
  ],
} satisfies Meta<typeof ManualControlOverlay>;

export default meta;

type Story = StoryObj<typeof meta>;

export const KeyReleaseKeepsDragDriving: Story = {
  play: async ({ canvas }) => {
    const feed = canvas.getByLabelText("Camera feed");
    const start = center(feed);
    const at = (dx: number) => ({ clientX: start.clientX + dx, clientY: start.clientY });
    const user = userEvent.setup();

    await user.pointer([
      { target: feed, coords: start, keys: "[MouseLeft>]" },
      { target: feed, coords: at(20) },
      { target: feed, coords: at(40) },
    ]);
    await waitFor(() => expect(pannedPushes(), "drag pans").toBeGreaterThan(0));

    await user.keyboard("{w>}");
    await user.keyboard("{/w}");
    mocked(worldClient.push).mockClear();

    await user.pointer([
      { target: feed, coords: at(60) },
      { target: feed, coords: at(80) },
      { target: feed, coords: at(100) },
    ]);

    await waitFor(() => expect(pannedPushes(), "drag pans after key release").toBeGreaterThan(0));

    await user.pointer({ target: feed, coords: at(100), keys: "[/MouseLeft]" });
  },
};
