import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { expect, fn, userEvent } from "storybook/test";

import { paletteView } from "../../../../../storybook/palette-view";
import { seed } from "../../../../../storybook/seed";
import { useHistoryExportStore } from "../../../store/history-export-store";
import { HistoryExportView } from "./history-export-view";

const meta = {
  title: "Core/Aware/Command palette/Views/HistoryExportView",
  component: HistoryExportView,
  tags: ["!autodocs"],
  args: { onClose: fn() },
  decorators: [paletteView()],
} satisfies Meta<typeof HistoryExportView>;

export default meta;

type Story = StoryObj<typeof meta>;

const cancel = fn();

// an export that ended before the screen opened is not shown again, so these end while it is open
function downloadingWhenOpened() {
  seed(useHistoryExportStore, {
    phase: "downloading",
    bytes: 48_213_907,
    options: { foxglove: true, internal: false },
  });
}

export const Default: Story = {
  play: async ({ canvas }) => {
    await userEvent.click(canvas.getByRole("switch", { name: "For Foxglove" }));
    await expect(canvas.getByRole("switch", { name: "For Foxglove" })).toBeChecked();
    await expect(canvas.getByRole("switch", { name: "Internal entities" })).not.toBeChecked();
    await expect(canvas.getByRole("button", { name: "Export" })).toBeVisible();
  },
};

export const Downloading: Story = {
  beforeEach: () => {
    cancel.mockClear();
    seed(useHistoryExportStore, {
      phase: "downloading",
      bytes: 48_213_907,
      cancel,
      options: { foxglove: true, internal: false },
    });
  },
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Downloading")).toBeVisible();
    await userEvent.click(canvas.getByRole("switch", { name: "Internal entities" }));
    await expect(canvas.getByRole("switch", { name: "Internal entities" })).not.toBeChecked();
    await userEvent.click(canvas.getByRole("button", { name: "Cancel" }));
    await expect(cancel).toHaveBeenCalledOnce();
  },
};

export const Saving: Story = {
  beforeEach: () => seed(useHistoryExportStore, { phase: "saving", bytes: 731_402_116 }),
  play: async ({ args, canvas }) => {
    await expect(canvas.getByText("Saving to Downloads")).toBeVisible();
    await userEvent.click(canvas.getByRole("button", { name: "Hide" }));
    await expect(args.onClose).toHaveBeenCalledOnce();
  },
};

export const Exported: Story = {
  beforeEach: downloadingWhenOpened,
  play: async ({ args, canvas }) => {
    seed(useHistoryExportStore, {
      phase: "done",
      bytes: 731_402_116,
      savedAs: "hydris-history-2026-11-17T04-12-09-114Z.mcap",
    });

    await expect(
      await canvas.findByText("Saved as hydris-history-2026-11-17T04-12-09-114Z.mcap"),
    ).toBeVisible();
    await userEvent.click(canvas.getByRole("button", { name: "Done" }));
    await expect(args.onClose).toHaveBeenCalledOnce();
  },
};

export const Cancelled: Story = {
  beforeEach: downloadingWhenOpened,
  play: async ({ canvas }) => {
    seed(useHistoryExportStore, { phase: "cancelled" });

    await expect(await canvas.findByText("Cancelled")).toBeVisible();
    await expect(canvas.getByRole("button", { name: "Export" })).toBeVisible();
  },
};

export const Failed: Story = {
  beforeEach: downloadingWhenOpened,
  play: async ({ canvas }) => {
    seed(useHistoryExportStore, {
      phase: "error",
      error: "unavailable: history recording is disabled on this node",
    });

    await expect(await canvas.findByRole("alert")).toHaveTextContent(
      "unavailable: history recording is disabled on this node",
    );
    await expect(canvas.getByRole("button", { name: "Try again" })).toBeVisible();
  },
};

export const ReopenedAfterExport: Story = {
  beforeEach: () =>
    seed(useHistoryExportStore, {
      phase: "done",
      bytes: 731_402_116,
      savedAs: "hydris-history-2026-11-17T04-12-09-114Z.mcap",
      options: { foxglove: true, internal: false },
    }),
  play: async ({ canvas }) => {
    await expect(await canvas.findByRole("button", { name: "Export" })).toBeVisible();
    await expect(canvas.queryByText("Exported")).toBeNull();
    await expect(canvas.getByRole("switch", { name: "For Foxglove" })).toBeChecked();
    await expect(canvas.getByRole("switch", { name: "Internal entities" })).not.toBeChecked();
  },
};
