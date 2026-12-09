import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { expect, fn, mocked, screen, userEvent, waitFor } from "storybook/test";

import { streamDownload } from "../../../../../lib/download";
import { paletteView } from "../../../../../storybook/palette-view";
import { DiagnosticExportView } from "./diagnostic-export-view";

const meta = {
  title: "Core/Aware/Command palette/Views/DiagnosticExportView",
  component: DiagnosticExportView,
  args: { onClose: fn() },
  decorators: [paletteView()],
} satisfies Meta<typeof DiagnosticExportView>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ canvas }) => {
    await expect(canvas.getByText("Engine logs")).toBeVisible();
    await expect(
      canvas.getByPlaceholderText("e.g. map tiles not loading after restart"),
    ).toBeVisible();
  },
};

export const ExportFails: Story = {
  play: async ({ args, canvas }) => {
    await userEvent.type(
      canvas.getByPlaceholderText("e.g. map tiles not loading after restart"),
      "Tiles missing after restart",
    );
    await userEvent.click(canvas.getByText("Export diagnostic"));
    await expect(await screen.findByText("streamDownload called from a story")).toBeInTheDocument();
    await expect(streamDownload).toHaveBeenCalledWith(
      expect.objectContaining({
        url: "http://storybook.invalid/diagnostic/export",
        method: "POST",
        body: JSON.stringify({ user_note: "Tiles missing after restart" }),
      }),
    );
    await waitFor(() => expect(canvas.getByText("Export diagnostic")).toBeVisible());
    await expect(args.onClose).not.toHaveBeenCalled();
  },
};

export const Exports: Story = {
  beforeEach: () => {
    mocked(streamDownload).mockResolvedValue({ kind: "saved", name: "dump.mcap" });
  },
  play: async ({ args, canvas }) => {
    await userEvent.click(canvas.getByText("Export diagnostic"));
    await expect(await screen.findByText("Saved as dump.mcap")).toBeInTheDocument();
    await expect(args.onClose).toHaveBeenCalledOnce();
  },
};

export const SecondPressBeforeTheDownloadStarts: Story = {
  parameters: { a11y: { test: "todo" } },
  // The save dialog is open, so the download has not started.
  beforeEach: () => {
    mocked(streamDownload).mockReturnValue(new Promise(() => {}));
  },
  play: async ({ canvas }) => {
    const user = userEvent.setup({ pointerEventsCheck: 0 });

    await user.click(canvas.getByText("Export diagnostic"));
    await expect(canvas.getByRole("button", { name: "Export diagnostic" })).toHaveAttribute(
      "aria-disabled",
      "true",
    );
    await user.click(canvas.getByText("Export diagnostic"));
    await expect(streamDownload).toHaveBeenCalledOnce();
  },
};

export const Exporting: Story = {
  parameters: { a11y: { test: "todo" } },
  beforeEach: () => {
    mocked(streamDownload).mockImplementation((opts) => {
      opts.onStart?.();
      opts.onProgress?.(12_345_678);

      return new Promise(() => {});
    });
  },
  play: async ({ canvas }) => {
    await userEvent.click(canvas.getByText("Export diagnostic"));
    await expect(await canvas.findByText("Cancel · 12.3 MB")).toBeVisible();
  },
};
