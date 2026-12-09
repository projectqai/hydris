import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";

import { entity } from "../../../../storybook/entities";
import { coreProviders } from "../../../../storybook/providers";
import { acceptPushes } from "../../../../storybook/requests";
import { seedEntities } from "../../../../storybook/seed";
import { CameraPanOverlay } from "./camera-pan-overlay";

const gateCamera = entity("cam-4", { label: "Gate camera", camera: { focalPoint: "cam-4.aim" } });

const aim = entity("cam-4.aim", {
  pose: { offset: { case: "polar", value: { azimuth: 137, elevation: -4, range: 620 } } },
});

const meta = {
  title: "Core/Aware/VideoStream/CameraPanOverlay",
  component: CameraPanOverlay,
  tags: ["!autodocs"],
  args: {
    camera: gateCamera,
    children: <View role="img" aria-label="Camera feed" className="h-full w-full bg-black" />,
  },
  argTypes: { camera: { control: false }, children: { control: false } },
  beforeEach: [() => seedEntities([gateCamera, aim]), acceptPushes],
  decorators: [
    (Story) => (
      <View className="h-[200px] w-[300px]">
        <Story />
      </View>
    ),
    coreProviders(),
  ],
} satisfies Meta<typeof CameraPanOverlay>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {};
