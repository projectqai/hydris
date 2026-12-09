import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { expect, fn, userEvent } from "storybook/test";

import { STORY_NOW } from "../../../../../storybook/clock";
import { paletteView } from "../../../../../storybook/palette-view";
import { seed } from "../../../../../storybook/seed";
import { useHistoryImportStore } from "../../../../mission-pack/history-import-store";
import { HistoryImportView } from "./history-import-view";

const meta = {
  title: "Core/Aware/Command palette/Views/HistoryImportView",
  component: HistoryImportView,
  tags: ["!autodocs"],
  args: { onClose: fn() },
  decorators: [paletteView()],
} satisfies Meta<typeof HistoryImportView>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ args, canvas }) => {
    await expect(canvas.getByText("Nothing to import")).toBeVisible();
    await userEvent.click(canvas.getByText("Done"));
    await expect(args.onClose).toHaveBeenCalledOnce();
  },
};

const confirm = fn();

export const ReviewsChannels: Story = {
  beforeEach: () => {
    confirm.mockClear();
    seed(useHistoryImportStore, {
      phase: "review",
      confirm,
      review: [
        {
          name: "harbour_0412.mcap",
          routing: {
            channels: [
              { name: "", checked: true },
              { name: "blue-force", checked: true },
            ],
            internal: true,
            internalChecked: false,
          },
          start: STORY_NOW - 3 * 3600_000,
          end: STORY_NOW - 2 * 3600_000 - 17 * 60_000,
          attachments: 4,
          channels: [
            {
              topic: "hydris/world",
              schema: "world.EntityChangeBatch",
              messages: 18_402,
              derived: false,
              checked: true,
            },
            {
              topic: "evidence/acoustic",
              schema: "google.protobuf.BytesValue",
              messages: 311,
              derived: false,
              checked: false,
            },
            {
              topic: "stream/cam-2/video_frame/detections",
              schema: "foxglove.ImageAnnotations",
              messages: 640,
              derived: true,
              checked: false,
            },
          ],
        },
      ],
    });
  },
  play: async ({ canvas }) => {
    await userEvent.click(canvas.getByRole("switch", { name: "evidence/acoustic" }));
    await expect(canvas.getByRole("switch", { name: "evidence/acoustic" })).toBeChecked();
    await userEvent.click(canvas.getByRole("switch", { name: "blue-force" }));
    await expect(canvas.getByRole("switch", { name: "blue-force" })).not.toBeChecked();
    await expect(
      canvas.queryByRole("switch", { name: "stream/cam-2/video_frame/detections" }),
    ).toBeNull();
    await expect(canvas.getByText("Not imported")).toBeVisible();
    await userEvent.click(canvas.getByRole("button", { name: "Import" }));
    await expect(confirm).toHaveBeenCalledOnce();
  },
};

export const NoSummary: Story = {
  beforeEach: () => {
    seed(useHistoryImportStore, {
      phase: "review",
      review: [
        {
          name: "harbour_0412.mcap",
          routing: null,
          attachments: 0,
          channels: null,
        },
      ],
    });
  },
  play: async ({ canvas }) => {
    await expect(
      canvas.getByText(
        "This file has no summary (it may be cut short): its channels are seen as it is imported, " +
          "and all of them are.",
      ),
    ).toBeVisible();
  },
};

export const UnreadableSummary: Story = {
  beforeEach: () => {
    seed(useHistoryImportStore, {
      phase: "review",
      review: [
        {
          name: "ridge_0907.mcap",
          routing: null,
          attachments: 0,
          channels: null,
          unreadable: "Skipped 0 instead of the specified 2048 bytes",
        },
      ],
    });
  },
  play: async ({ canvas }) => {
    await expect(
      canvas.getByText(
        "Could not read this file's summary: Skipped 0 instead of the specified 2048 bytes. " +
          "All of its channels are imported.",
      ),
    ).toBeVisible();
    await expect(canvas.queryByText(/may be cut short/)).toBeNull();
  },
};

const cancel = fn();

export const Importing: Story = {
  beforeEach: () => {
    cancel.mockClear();
    seed(useHistoryImportStore, {
      phase: "importing",
      file: "ridge_0908.mcap",
      index: 1,
      count: 3,
      share: 0.423,
      cancel,
    });
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByRole("progressbar", { name: "Importing (2 of 3)" })).toHaveAttribute(
      "aria-valuenow",
      "42",
    );
    await userEvent.click(canvas.getByRole("button", { name: "Cancel" }));
    await expect(cancel).toHaveBeenCalledOnce();
  },
};

export const Finishing: Story = {
  beforeEach: () => {
    seed(useHistoryImportStore, {
      phase: "finishing",
      file: "ridge_0909.mcap",
      index: 2,
      count: 3,
      share: -1,
    });
  },
  play: async ({ args, canvas }) => {
    await expect(canvas.getByText("Finishing (3 of 3)")).toBeVisible();
    await expect(canvas.queryByRole("progressbar")).toBeNull();
    await userEvent.click(canvas.getByRole("button", { name: "Hide" }));
    await expect(args.onClose).toHaveBeenCalledOnce();
  },
};

const HISTORY_FROM = STORY_NOW - 26 * 3600_000;

const HISTORY_TO = STORY_NOW - 90_000;

export const Merged: Story = {
  beforeEach: () => {
    seed(useHistoryImportStore, {
      phase: "done",
      file: "ridge_0909.mcap",
      index: 2,
      count: 3,
      share: 1,
      messages: 28_353,
      from: new Date(HISTORY_FROM).toISOString(),
      to: new Date(HISTORY_TO).toISOString(),
    });
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByText(`${(28_353).toLocaleString()} added`)).toBeVisible();
    await expect(
      canvas.getByText(
        `History now spans ${new Date(HISTORY_FROM).toLocaleString()} – ` +
          new Date(HISTORY_TO).toLocaleString(),
      ),
    ).toBeVisible();
  },
};

export const FailsAfterTwoOfThreeMerged: Story = {
  beforeEach: () => {
    seed(useHistoryImportStore, {
      phase: "error",
      file: "ridge_0909.mcap",
      index: 2,
      count: 3,
      messages: 1245,
      error: "merge ridge_0909.mcap: no space left on device",
    });
  },
  play: async ({ args, canvas }) => {
    await expect(canvas.getByText("Import failed (3 of 3)")).toBeVisible();
    await expect(canvas.getByRole("alert")).toHaveTextContent(
      "merge ridge_0909.mcap: no space left on device",
    );
    await expect(canvas.getByText(`2 of 3 merged: ${(1245).toLocaleString()} added`)).toBeVisible();
    await userEvent.click(canvas.getByText("Done"));
    await expect(args.onClose).toHaveBeenCalledOnce();
  },
};

export const FailsOnTheFirstFile: Story = {
  beforeEach: () => {
    seed(useHistoryImportStore, {
      phase: "error",
      file: "ridge_0907.mcap",
      index: 0,
      count: 3,
      error: "Cancelled",
    });
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Import failed (1 of 3)")).toBeVisible();
    await expect(canvas.queryByText(/merged:/)).toBeNull();
  },
};
