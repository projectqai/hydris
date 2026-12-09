import type { Canvas } from "@hydris/ui/storybook/queries";
import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { expect, fn, mocked, userEvent } from "storybook/test";

import { searchLocations } from "../../../../../lib/location-search";
import { paletteView } from "../../../../../storybook/palette-view";
import { useMapEngineStore } from "../../../store/map-engine-store";
import { GoToView } from "./go-to-view";

const meta = {
  title: "Core/Aware/Command palette/Views/GoToView",
  component: GoToView,
  tags: ["!autodocs"],
  args: { onClose: fn(), autoFocus: false },
  decorators: [paletteView({ height: "h-80" })],
} satisfies Meta<typeof GoToView>;

export default meta;

type Story = StoryObj<typeof meta>;

function addressBox(canvas: Canvas) {
  return canvas.getByRole("combobox", { name: "Address" });
}

export const Default: Story = {
  play: async ({ canvas }) => {
    await userEvent.type(addressBox(canvas), "Ber");

    await expect(await canvas.findByText("Bergen")).toBeVisible();
    await expect(canvas.getByText("Bern-Mittelland, Switzerland")).toBeVisible();
    await expect(canvas.getByText("3 results")).toBeInTheDocument();
  },
};

export const EmptyQuery: Story = {
  play: async ({ canvas }) => {
    await expect(canvas.getByPlaceholderText("Search address or place...")).toBeVisible();
    await expect(canvas.queryByRole("progressbar", { name: "Searching" })).toBeNull();
    await expect(canvas.getByLabelText("Go to coordinates")).toBeDisabled();
  },
};

export const Searching: Story = {
  beforeEach: () => {
    mocked(searchLocations).mockReturnValue(new Promise(() => {}));
  },
  play: async ({ canvas }) => {
    await userEvent.type(addressBox(canvas), "Ber");

    await expect(await canvas.findByRole("progressbar", { name: "Searching" })).toBeVisible();
  },
};

export const NoResults: Story = {
  play: async ({ canvas }) => {
    await userEvent.type(addressBox(canvas), "Lisbon");

    await expect(await canvas.findByText("No results found")).toBeVisible();
  },
};

export const SearchFailed: Story = {
  beforeEach: () => {
    mocked(searchLocations).mockRejectedValue(new Error("searchLocations called from a story"));
  },
  play: async ({ canvas }) => {
    await userEvent.type(addressBox(canvas), "Ber");

    await expect(await canvas.findByText("Search failed")).toBeVisible();
  },
};

export const GoesToPressedPlace: Story = {
  play: async ({ args, canvas }) => {
    await userEvent.type(addressBox(canvas), "Ber");
    await userEvent.click(await canvas.findByText("Bern"));
    await userEvent.click(canvas.getByLabelText("Go to coordinates"));

    await expect(useMapEngineStore.getState().flyToTarget).toMatchObject({
      lat: 46.9481,
      lng: 7.4474,
    });
    await expect(args.onClose).toHaveBeenCalledOnce();
  },
};
