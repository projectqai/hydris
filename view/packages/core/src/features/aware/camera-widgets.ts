import type { WidgetGroup } from "@hydris/ui/layout/types";
import { ScanLine, Video } from "lucide-react-native";

export const CAMERA_WIDGETS: WidgetGroup[] = [
  {
    tab: "Cameras",
    icon: Video,
    widgets: [
      {
        id: "camera:feed",
        label: "Camera",
        description: "Live video feed",
        icon: Video,
      },
      {
        id: "cameraCalibration",
        label: "Calibration",
        description: "Patterns to film: latency clock, checkerboard, focus, levels",
        icon: ScanLine,
      },
    ],
    createContent: (widgetId) =>
      widgetId === "cameraCalibration"
        ? { type: "component", componentId: "cameraCalibration" }
        : { type: "camera" },
  },
];
