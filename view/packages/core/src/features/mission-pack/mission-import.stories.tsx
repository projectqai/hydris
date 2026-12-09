import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { expect, fn, screen, userEvent, waitFor, within } from "storybook/test";

import { worldClient } from "../../lib/api/world-client";
import { acceptPushes } from "../../storybook/requests";
import { exactToasts } from "../../storybook/toasts";
import { DropZone } from "./drop-zone";
import { importMissionPack } from "./use-mission-pack";

const pack = { kind: "web" as const, file: new File(["pack"], "ridge-patrol.zip") };

function holdUploads() {
  const realFetch = window.fetch;

  window.fetch = (input, init) => {
    if (!String(input).includes("/artifacts/")) return realFetch(input, init);

    return new Promise((_, reject) =>
      init?.signal?.addEventListener("abort", () =>
        reject(new DOMException("aborted", "AbortError")),
      ),
    );
  };

  return () => {
    window.fetch = realFetch;
  };
}

function toastWith(text: string): HTMLElement {
  const toast = screen.getByText(text).closest("[data-sonner-toast]");

  if (!(toast instanceof HTMLElement)) throw new Error(`no toast reads ${text}`);

  return toast;
}

const meta = {
  title: "Core/MissionPack/Import",
  render: () => <View />,
  tags: ["!autodocs"],
  beforeEach: () => {
    acceptPushes();

    return holdUploads();
  },
} satisfies Meta;

export default meta;

type Story = StoryObj<typeof meta>;

export const CancelEndsOnCancelledWithoutAButton: Story = {
  play: async () => {
    const imported = importMissionPack(pack);

    await screen.findByText("Uploading…");
    await userEvent.click(within(toastWith("Uploading…")).getByRole("button", { name: "Cancel" }));
    await expect(await imported).toBe(false);

    const cancelled = await waitFor(() => toastWith("Cancelled"));

    await expect(within(cancelled).queryByRole("button", { name: "Cancel" })).toBeNull();
    // A toast closed by its action is flagged removed during the click, before this text shows.
    await expect(cancelled, "Cancelled stays readable").toHaveAttribute("data-removed", "false");
  },
};

const imported = fn();
const importingIntoHistory = fn();

function drop(...names: string[]) {
  const files = new DataTransfer();

  for (const name of names) files.items.add(new File([name], name));

  window.dispatchEvent(new DragEvent("drop", { dataTransfer: files, cancelable: true }));
}

export const DropOfMixedKindsIsRefused: Story = {
  render: () => <DropZone onImported={imported} onImportIntoHistory={importingIntoHistory} />,
  play: async () => {
    drop("ridge-patrol.zip", "sortie-2.mcap");

    await expect(await exactToasts(1)).toEqual(["Drop one kind of file at a time"]);
    await expect(worldClient.push).not.toHaveBeenCalled();
    await expect(imported).not.toHaveBeenCalled();
    await expect(importingIntoHistory).not.toHaveBeenCalled();
  },
};
