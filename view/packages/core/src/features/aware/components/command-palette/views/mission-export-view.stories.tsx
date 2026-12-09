import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { expect, fn, mocked, screen, userEvent, waitFor } from "storybook/test";

import { streamDownload } from "../../../../../lib/download";
import { paletteView } from "../../../../../storybook/palette-view";
import { MissionExportView } from "./mission-export-view";

const meta = {
  title: "Core/Aware/Command palette/Views/MissionExportView",
  component: MissionExportView,
  args: { onClose: fn() },
  parameters: { a11y: { test: "todo" } },
  decorators: [paletteView()],
} satisfies Meta<typeof MissionExportView>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Always")).toBeVisible();
    await expect(canvas.getByRole("switch", { name: "Media & files" })).toBeVisible();
  },
};

export const SendsChosenParts: Story = {
  play: async ({ canvas }) => {
    await userEvent.click(canvas.getByRole("switch", { name: "Access policy" }));
    await userEvent.click(canvas.getByText("Export mission pack"));
    await waitFor(() => expect(streamDownload).toHaveBeenCalledOnce());
    await expect(streamDownload).toHaveBeenCalledWith(
      expect.objectContaining({
        url: "http://storybook.invalid/mission/export",
        method: "POST",
        body: JSON.stringify({
          include_mission_kit: true,
          with_artifacts: true,
          with_policy: false,
        }),
      }),
    );
  },
};

export const PressingARowLabelToggles: Story = {
  play: async ({ canvas }) => {
    await userEvent.click(canvas.getByText("Rules for who can connect and make changes"));
    await expect(canvas.getByRole("switch", { name: "Access policy" })).toHaveAttribute(
      "aria-checked",
      "false",
    );
  },
};

export const ClosesAfterExport: Story = {
  beforeEach: () => {
    mocked(streamDownload).mockResolvedValue({ kind: "saved", name: "pack.zip" });
  },
  play: async ({ args, canvas }) => {
    await userEvent.click(canvas.getByText("Export mission pack"));
    await waitFor(() => expect(args.onClose).toHaveBeenCalledOnce());
  },
};

export const Exporting: Story = {
  beforeEach: () => {
    mocked(streamDownload).mockImplementation((opts) => {
      opts.onStart?.();
      opts.onProgress?.(12_345_678);

      return new Promise(() => {});
    });
  },
  play: async ({ args, canvas }) => {
    await userEvent.click(canvas.getByText("Export mission pack"));
    await expect(await canvas.findByText("Cancel · 12.3 MB")).toBeVisible();
    await expect(args.onClose).not.toHaveBeenCalled();
  },
};

export const SecondPressBeforeTheDownloadStarts: Story = {
  // The save dialog is open or the layout is saving, so the download has not started.
  beforeEach: () => {
    mocked(streamDownload).mockReturnValue(new Promise(() => {}));
  },
  play: async ({ canvas }) => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });

    await user.click(canvas.getByText("Export mission pack"));
    await expect(canvas.getByRole("button", { name: "Export mission pack" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await user.click(canvas.getByText("Export mission pack"));
    await expect(streamDownload).toHaveBeenCalledOnce();
  },
};

export const ExportFails: Story = {
  play: async ({ args, canvas }) => {
    await userEvent.click(canvas.getByText("Export mission pack"));
    await expect(await screen.findByText("streamDownload called from a story")).toBeInTheDocument();
    await waitFor(() => expect(canvas.getByText("Export mission pack")).toBeVisible());
    await expect(args.onClose).not.toHaveBeenCalled();
  },
};
