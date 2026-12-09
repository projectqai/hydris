import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { expect, fn } from "storybook/test";

import { localClock, STORY_NOW } from "../../../../storybook/clock";
import { readyAsset } from "../../../../storybook/entities";
import { recorderService } from "../../../../storybook/recorder";
import { historyNeverAnswers } from "../../../../storybook/requests";
import { seed, seedEntities } from "../../../../storybook/seed";
import { useHistoryStore } from "../../store/history-store";
import { ContextStrip } from "./context-strip";

function seedRecorder(state: { paused: boolean; bytes: number; budget: number }) {
  seedEntities([readyAsset("radar-1"), recorderService(state)], { stream: { kind: "connected" } });
  historyNeverAnswers();
  seed(useHistoryStore, { available: true });
}

function toMinute(label: string) {
  return (name: string) => name.slice(0, -2) === label.slice(0, -2);
}

const meta = {
  title: "Core/Aware/Top bar/ContextStrip",
  component: ContextStrip,
  tags: ["!autodocs"],
  parameters: { layout: "centered" },
} satisfies Meta<typeof ContextStrip>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  beforeEach: () => seedEntities([readyAsset("radar-1")], { stream: { kind: "connected" } }),
  play: async ({ canvas }) => {
    await expect(canvas.getByRole("status", { name: "Connected" })).toBeVisible();
    await expect(
      canvas.getByRole("group", { name: toMinute(`Local time ${localClock(STORY_NOW)}`) }),
    ).toBeVisible();
    await expect(
      canvas.getByRole("group", {
        name: toMinute(`Zulu time ${new Date(STORY_NOW).toISOString().slice(11, 19)}`),
      }),
    ).toBeVisible();
    await expect(
      canvas.getByText(
        new Date(STORY_NOW).toLocaleDateString("en-GB", { day: "2-digit", month: "short" }),
      ),
    ).toBeVisible();
    await expect(canvas.queryByRole("button")).toBeNull();
  },
};

export const Connecting: Story = {
  play: async ({ canvas }) => {
    await expect(canvas.getByRole("status", { name: "Connecting" })).toBeVisible();
  },
};

export const Disconnected: Story = {
  beforeEach: () =>
    seedEntities([], { stream: { kind: "retrying", error: new Error("Engine unreachable") } }),
  play: async ({ canvas }) => {
    await expect(canvas.getByRole("status", { name: "Disconnected" })).toBeVisible();
  },
};

export const Recording: Story = {
  args: { onOpenTimeline: fn() },
  beforeEach: () => seedRecorder({ paused: false, bytes: 12 * 2 ** 30, budget: 100 * 2 ** 30 }),
  play: async ({ canvas, args, userEvent }) => {
    const button = canvas.getByRole("button", {
      name: "Recording, 12% of storage used, open timeline",
    });
    await expect(button).toBeVisible();
    await userEvent.click(button);
    await expect(args.onOpenTimeline).toHaveBeenCalled();
  },
};

export const RecordingStopped: Story = {
  args: { onOpenTimeline: fn() },
  beforeEach: () => seedRecorder({ paused: true, bytes: 12 * 2 ** 30, budget: 100 * 2 ** 30 }),
  play: async ({ canvas }) => {
    await expect(
      canvas.getByRole("button", { name: "Recording stopped, 12% of storage used, open timeline" }),
    ).toBeVisible();
  },
};

export const NoRecorderMetrics: Story = {
  beforeEach: () => {
    seedEntities([readyAsset("radar-1")], { stream: { kind: "connected" } });
    historyNeverAnswers();
    seed(useHistoryStore, { available: true });
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByRole("status", { name: "Connected" })).toBeVisible();
    await expect(canvas.queryByTestId("recorder-indicator")).toBeNull();
  },
};
