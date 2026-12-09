import { toast } from "@hydris/ui/lib/sonner";
import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { screen } from "storybook/test";

import { formatUploadProgress } from "../features/mission-pack/upload-artifact";

const meta = {
  title: "Core/Toasts",
  render: () => <View />,
  tags: ["!autodocs"],
  beforeEach: () => () => {
    toast.dismiss();
  },
} satisfies Meta;

export default meta;

type Story = StoryObj<typeof meta>;

const stay = { duration: Infinity };
const noop = () => {};

// web sonner's toaster mounts after the story and drops toasts sent before it subscribes
function shows(title: string, send: () => void): Story {
  return {
    play: async () => {
      send();
      await screen.findByText(title);
    },
  };
}

export const Plain = shows("Starting", () => toast("Starting", stay));

export const PlainWithActions = shows("Shared layout applied", () =>
  toast("Shared layout applied", {
    ...stay,
    action: { label: "Save", onClick: noop },
    cancel: { label: "Dismiss", onClick: noop },
  }),
);

export const Success = shows("Copied to clipboard", () =>
  toast.success("Copied to clipboard", stay),
);

export const SuccessWithDescription = shows("Camera restarted", () =>
  toast.success("Camera restarted", { ...stay, description: "Stream back after 3 s" }),
);

export const SuccessWithDismiss = shows("Mission loaded", () =>
  toast.success("Mission loaded", { ...stay, action: { label: "Dismiss", onClick: noop } }),
);

export const ErrorTitleOnly = shows("A mission pack is already loading", () =>
  toast.error("A mission pack is already loading", stay),
);

export const ErrorWithDescription = shows("Failed", () =>
  toast.error("Failed", { ...stay, description: "Port 8554 already in use" }),
);

export const ErrorWithDismissAction = shows("Could not import harbour-patrol.zip", () =>
  toast.error("Could not import harbour-patrol.zip", {
    ...stay,
    description:
      "The manifest names a file the pack does not contain. " +
      "Hydris could not finish cleaning up, so a partial import may remain.",
    action: { label: "Dismiss", onClick: noop },
  }),
);

export const ErrorWithDismissCancel = shows("Slew camera", () =>
  toast.error("Slew camera", {
    ...stay,
    description: "Target is outside the camera's pan range",
    cancel: { label: "Dismiss", onClick: noop },
  }),
);

export const Warning = shows("URL is very long and may not work in all browsers", () =>
  toast.warning("URL is very long and may not work in all browsers", stay),
);

export const InfoWithDescription = shows("Screen locked", () =>
  toast.info("Screen locked", { ...stay, description: "Open command menu to unlock" }),
);

export const InfoWithActions = shows("System update available", () =>
  toast.info("System update available", {
    ...stay,
    action: { label: "Download Now", onClick: noop },
    cancel: { label: "Dismiss", onClick: noop },
  }),
);

export const InfoWithDismiss = shows("Import cancelled", () =>
  toast.info("Import cancelled", {
    ...stay,
    description: "coastline.mbtiles",
    action: { label: "Dismiss", onClick: noop },
  }),
);

export const Loading = shows("Loading mission…", () => toast.loading("Loading mission…", stay));

export const LoadingWithProgress = shows("Uploading…", () =>
  toast.loading("Uploading…", {
    ...stay,
    description: formatUploadProgress(48_000_000, 120_000_000),
    action: { label: "Cancel", onClick: noop },
  }),
);

export const LoadingWithTwoLines = shows("Finishing import…", () =>
  toast.loading("Finishing import…", {
    ...stay,
    description: `coastline.mbtiles\n${formatUploadProgress(120_000_000, 120_000_000)}`,
    action: { label: "Cancel", onClick: noop },
  }),
);

export const Stacked = shows("Mission loaded", () => {
  toast.info("Screen locked", { ...stay, description: "Open command menu to unlock" });
  toast.error("Failed", { ...stay, description: "Port 8554 already in use" });
  toast.success("Mission loaded", stay);
});
