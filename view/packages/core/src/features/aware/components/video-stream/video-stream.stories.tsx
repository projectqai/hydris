import { EntityComponent } from "@projectqai/proto/components";
import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { expect, fn, mocked } from "storybook/test";

import { STORY_NOW } from "../../../../storybook/clock";
import { entity } from "../../../../storybook/entities";
import { coreProviders } from "../../../../storybook/providers";
import { seed, seedEntities } from "../../../../storybook/seed";
import { useHistoryStore } from "../../store/history-store";
import { useOverlayStore } from "../../store/overlay-store";
import type { ConnectionState, MediaMode, VideoSource } from "./types";
import { useMediaSubscription } from "./use-media-subscription";
import { VideoStream } from "./video-stream";

const CAMERA = "simcam-3";

function plays(
  source: VideoSource,
  connectionState: ConnectionState = "connected",
  mode: MediaMode = "synced",
) {
  mocked(useMediaSubscription).mockReturnValue({
    stream: null,
    receiver: null,
    connectionState,
    error: null,
    source,
    mode,
    delayMs: 400,
    retry: fn(),
    frame: fn(),
  });
}

function rewound() {
  seed(useHistoryStore, {
    anchor: { recAt: STORY_NOW - 600_000, wallAt: 0, rate: 1, paused: true, generation: 1 },
  });
}

const meta = {
  title: "Core/Aware/Video stream/VideoStream",
  component: VideoStream,
  tags: ["!autodocs"],
  args: {
    entityId: CAMERA,
    component: "video_frame",
    objectFit: "contain",
    cameraEntityId: CAMERA,
  },
  // the engine measures how late the camera's frames, and the detections citing them, arrive
  beforeEach: () =>
    seedEntities([
      entity(CAMERA, {
        stream: {
          streams: [{ component: EntityComponent.EntityComponentVideoFrame, latencyMs: 140 }],
        },
      }),
    ]),
  decorators: [
    (Story) => (
      <View className="aspect-video w-96 bg-black">
        <Story />
      </View>
    ),
    coreProviders(),
  ],
} satisfies Meta<typeof VideoStream>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  beforeEach: () => plays({ kind: "live" }),
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Live")).toBeVisible();
    await expect(canvas.getByLabelText("Camera latency 140ms")).toBeVisible();
  },
};

// a replay has no latency of its own: its frames are placed where they were recorded
export const Recorded: Story = {
  beforeEach: [() => plays({ kind: "recorded" }), rewound],
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Recorded")).toBeVisible();
    await expect(canvas.queryByText("140ms")).toBeNull();
  },
};

export const NoMarkerUntilPlaying: Story = {
  beforeEach: [() => plays({ kind: "recorded" }, "unrecorded"), rewound],
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Not recorded at this time")).toBeVisible();
    await expect(canvas.queryByText("Recorded")).toBeNull();
  },
};

// The map's detections switch is off. The server draws none into the frames, which stay in step.
export const DetectionsOffOnTheMap: Story = {
  beforeEach: () => {
    plays({ kind: "live" });
    useOverlayStore.getState().toggle("visualization", "detections");
  },
  play: async ({ canvas }) => {
    await expect(useMediaSubscription).toHaveBeenLastCalledWith(
      CAMERA,
      "video_frame",
      "synced",
      null,
      false,
    );
    await expect(canvas.getByText("Live")).toBeVisible();
    await expect(canvas.queryByRole("button")).toBeNull();
  },
};
