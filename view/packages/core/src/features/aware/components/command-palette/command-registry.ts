import type { PaletteMode } from "@hydris/ui/command-palette/palette-reducer";
import type { LayoutNode } from "@hydris/ui/layout/types";
import { toast } from "@hydris/ui/lib/sonner";
import type { LucideIcon } from "lucide-react-native";
import {
  Activity,
  Blocks,
  Download,
  Eye,
  FlaskConical,
  History,
  Layout,
  Link2,
  ListChecks,
  Lock,
  Map,
  MapPin,
  MousePointerClick,
  Package,
  Pencil,
  RotateCcw,
  Save,
  Settings,
  SunMoon,
  Upload,
  ZoomIn,
  ZoomOut,
} from "lucide-react-native";

import { errorMessage } from "../../../../lib/api/error-message";
import { HISTORY_IMPORT_AVAILABLE } from "../../../mission-pack/history-features";
import { PRESET_KEYBINDS, PRESETS } from "../../presets";
import { setExperimental } from "../../store/experimental";
import { clearHistory } from "../../store/history-store";
import { mapEngineActions } from "../../store/map-engine-store";
import { useMapStore } from "../../store/map-store";
import { useMissionKitStore } from "../../store/mission-kit-store";
import { useOverlayStore } from "../../store/overlay-store";
import { resetWorld } from "../../store/reset-world";
import { useSelectionStore } from "../../store/selection-store";
import { useThemeStore } from "../../store/theme-store";
import { PLUGINS_CATEGORY } from "../configuration-modal/use-config-tree";

export type Command = {
  id: string;
  label: string;
  description?: string;
  icon: LucideIcon;
  shortcut?: string;
  category:
    | "configuration"
    | "display"
    | "overlay"
    | "map"
    | "preset"
    | "layout"
    | "selection"
    | "sharing"
    | "save-shared-view"
    | "world";
  action: () => void;
  mode?: PaletteMode;
  holdToConfirm?: boolean;
};

export type LayoutActions = {
  presetSelect: (id: string) => void;
  customize: () => void;
  resetLayout: () => void;
  shareView: () => void;
  saveCustomTree: (presetId: string, tree: LayoutNode) => void;
  clearCustomTree: (presetId: string) => void;
  toggleScreenLock: () => boolean;
};

export type MissionPackActions = {
  importFromPicker: () => Promise<void>;
  importIntoHistoryFromPicker: () => Promise<void>;
  importMbtilesFromPicker: () => Promise<void>;
};

export const MISSION_IMPORT_COMMAND_ID = "world-mission-import";

const EXPERIMENTAL_OFF_COMMAND_ID = "experimental-off";

// shown at the top of the commands list, in this order
export const PINNED_COMMAND_IDS = [
  EXPERIMENTAL_OFF_COMMAND_ID,
  MISSION_IMPORT_COMMAND_ID,
  "manage-plugins",
  "configuration",
  "world-reset",
];

export function buildCommands(
  layout: LayoutActions,
  missionPack: MissionPackActions,
  canFollowSelection: boolean,
  experimental: boolean,
): Command[] {
  const commands: Command[] = [
    {
      id: "configuration",
      label: "Configuration",
      description: "Device and sensor settings",
      icon: Settings,
      category: "configuration",
      action: () => {},
      mode: { kind: "config" },
    },
    {
      id: "manage-plugins",
      label: "Manage plugins",
      description: "Browse and configure plugins",
      icon: Blocks,
      category: "configuration",
      action: () => {},
      mode: { kind: "config", focusCategory: PLUGINS_CATEGORY },
    },

    // Display
    {
      id: "display-dark-theme",
      label: "Switch to dark theme",
      icon: SunMoon,
      category: "display",
      action: () => useThemeStore.getState().setPreference("dark"),
    },
    {
      id: "display-light-theme",
      label: "Switch to light theme",
      icon: SunMoon,
      category: "display",
      action: () => useThemeStore.getState().setPreference("light"),
    },
    {
      id: "display-system-theme",
      label: "Use system theme",
      icon: SunMoon,
      category: "display",
      action: () => useThemeStore.getState().setPreference("system"),
    },
    {
      id: "display-lock-screen",
      label: "Toggle screen lock",
      description: "Block touch and keyboard input to prevent accidental interaction",
      icon: Lock,
      category: "display",
      action: () => {
        const locked = layout.toggleScreenLock();

        if (locked) {
          toast.info("Screen locked", { description: "Open command menu to unlock" });
        } else {
          toast.success("Screen unlocked");
        }
      },
    },

    // Layout
    {
      id: "layout-customize",
      label: "Customize layout",
      icon: Pencil,
      category: "layout",
      action: () => layout.customize(),
    },
    {
      id: "layout-reset",
      label: "Reset layout to preset",
      icon: RotateCcw,
      category: "layout",
      action: () => layout.resetLayout(),
    },
    // Map
    {
      id: "map-go-to",
      label: "Go to",
      description: "Fly to an address, MGRS reference or coordinates",
      icon: MapPin,
      category: "map",
      action: () => {},
      mode: { kind: "go-to" },
    },
    {
      id: "map-dark",
      label: "Switch to dark map",
      icon: Map,
      category: "map",
      action: () => {
        useMapStore.getState().setLayer("dark");
      },
    },
    {
      id: "map-satellite",
      label: "Switch to satellite map",
      icon: Map,
      category: "map",
      action: () => {
        useMapStore.getState().setLayer("satellite");
      },
    },
    {
      id: "map-street",
      label: "Switch to street map",
      icon: Map,
      category: "map",
      action: () => {
        useMapStore.getState().setLayer("street");
      },
    },
    {
      id: "map-zoom-in",
      label: "Zoom in",
      icon: ZoomIn,
      category: "map",
      action: () => mapEngineActions.zoomIn(),
    },
    {
      id: "map-zoom-out",
      label: "Zoom out",
      icon: ZoomOut,
      category: "map",
      action: () => mapEngineActions.zoomOut(),
    },

    // Overlays
    {
      id: "overlay-tracks-blue",
      label: "Toggle blue tracks",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("tracks", "blue"),
    },
    {
      id: "overlay-coverage",
      label: "Toggle coverage area",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("visualization", "coverage"),
    },
    {
      id: "overlay-datalinks",
      label: "Toggle datalinks",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("network", "datalinks"),
    },
    {
      id: "overlay-sensors-degraded",
      label: "Toggle degraded sensors",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("sensors", "degraded"),
    },
    {
      id: "overlay-shapes",
      label: "Toggle geoshapes",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("visualization", "shapes"),
    },
    {
      id: "overlay-detections",
      label: "Toggle detections",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("visualization", "detections"),
    },
    {
      id: "overlay-track-history",
      label: "Toggle track history",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("visualization", "trackHistory"),
    },
    {
      id: "overlay-tracks-neutral",
      label: "Toggle neutral tracks",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("tracks", "neutral"),
    },
    {
      id: "overlay-sensors-online",
      label: "Toggle online sensors",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("sensors", "online"),
    },
    {
      id: "overlay-tracks-red",
      label: "Toggle red tracks",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("tracks", "red"),
    },
    {
      id: "overlay-tracks-unknown",
      label: "Toggle unknown tracks",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("tracks", "unknown"),
    },
    {
      id: "overlay-tracks-unclassified",
      label: "Toggle unclassified tracks",
      icon: Eye,
      category: "overlay",
      action: () => useOverlayStore.getState().toggle("tracks", "unclassified"),
    },

    // Presets
    {
      id: "preset-inspect",
      label: "Switch to Inspect",
      icon: Layout,
      shortcut: PRESET_KEYBINDS.inspect,
      category: "preset",
      action: () => layout.presetSelect("inspect"),
    },
    {
      id: "preset-review",
      label: "Switch to Review",
      icon: Layout,
      shortcut: PRESET_KEYBINDS.review,
      category: "preset",
      action: () => layout.presetSelect("review"),
    },
    {
      id: "preset-survey",
      label: "Switch to Survey",
      icon: Layout,
      shortcut: PRESET_KEYBINDS.survey,
      category: "preset",
      action: () => layout.presetSelect("survey"),
    },
    {
      id: "preset-watch",
      label: "Switch to Watch",
      icon: Layout,
      shortcut: PRESET_KEYBINDS.watch,
      category: "preset",
      action: () => layout.presetSelect("watch"),
    },

    // Selection
    {
      id: "selection-clear",
      label: "Clear selection",
      icon: MousePointerClick,
      category: "selection",
      action: () => useSelectionStore.getState().clearSelection(),
    },

    // Sharing
    {
      id: "sharing-copy-link",
      label: "Copy share link",
      description: "Link with current layout, layers and filters",
      icon: Link2,
      category: "sharing",
      action: () => layout.shareView(),
    },

    // World
    {
      id: MISSION_IMPORT_COMMAND_ID,
      label: "Load mission pack",
      description: "Load a mission pack (.zip) or diagnostic dump (.mcap) from a file",
      icon: Upload,
      category: "world",
      action: () => {
        void missionPack.importFromPicker();
      },
    },
    ...(HISTORY_IMPORT_AVAILABLE
      ? [
          {
            id: "history-import",
            label: "Import into history",
            description:
              "Merge recordings (.mcap) into the recorded history, keeping what is there; the live world is untouched",
            icon: History,
            category: "world" as const,
            action: () => {
              void missionPack.importIntoHistoryFromPicker();
            },
          },
        ]
      : []),
    {
      id: "world-mbtiles-import",
      label: "Import offline map",
      description: "Load a .mbtiles tileset",
      icon: Map,
      category: "world",
      action: () => {
        void missionPack.importMbtilesFromPicker();
      },
    },
    {
      id: "world-mission-export",
      label: "Export mission pack",
      description: "Download the current world state as a mission pack",
      icon: Package,
      category: "world",
      action: () => {},
      mode: { kind: "mission-export" },
    },
  ];

  if (canFollowSelection) {
    commands.push({
      id: "selection-follow",
      label: "Toggle follow mode",
      icon: Eye,
      category: "selection",
      action: () => useSelectionStore.getState().toggleFollow(),
    });
  }

  commands.push({
    id: "world-mission-health",
    label: "Mission health",
    description: "Mission state overview",
    icon: Activity,
    category: "world",
    action: () => {},
    mode: { kind: "mission-health" },
  });

  commands.push({
    id: "world-asset-readiness",
    label: "Asset readiness",
    description: "Assets not yet ready or on the map",
    icon: ListChecks,
    category: "world",
    action: () => {},
    mode: { kind: "asset-readiness" },
  });

  commands.push({
    id: "world-diagnostic-export",
    label: "Report a bug",
    description: "Export a diagnostic dump (.mcap): world state, recorded history, logs, artifacts",
    icon: Download,
    category: "world",
    action: () => {},
    mode: { kind: "diagnostic-export" },
  });

  commands.push({
    id: "world-reset",
    label: "Reset world",
    description: "Clears all entities including persisted data",
    icon: RotateCcw,
    category: "world",
    holdToConfirm: true,
    action: () => {
      resetWorld()
        .then(() => toast.success("All world data cleared"))
        .catch((err) => toast.error(errorMessage(err) || "World reset failed"));
    },
  });

  commands.push({
    id: "history-export",
    label: "Export history",
    description: "Download the recorded history (.mcap), to import into a history elsewhere",
    icon: Download,
    category: "world",
    action: () => {},
    mode: { kind: "history-export" },
  });

  commands.push({
    id: "history-clear",
    label: "Clear history",
    description: "Deletes the recorded history (Reset world keeps it); recording continues",
    icon: History,
    category: "world",
    holdToConfirm: true,
    action: () => {
      clearHistory()
        .then(() => toast.success("Recorded history cleared"))
        .catch((err) => toast.error(errorMessage(err) || "Clearing history failed"));
    },
  });

  const pending = useMissionKitStore.getState().pendingLayout;

  if (pending) {
    for (const preset of PRESETS) {
      commands.push({
        id: `save-shared-view-${preset.id}`,
        label: `Save to ${preset.name}`,
        icon: Save,
        category: "save-shared-view",
        action: () => {
          const p = useMissionKitStore.getState().pendingLayout;

          if (!p) return;
          useMissionKitStore
            .getState()
            .save(preset.id, preset.name, p.tree)
            .then((outcome) => {
              if (outcome === "no-node") {
                toast.error("Could not save layout: local node unknown");

                return;
              }

              layout.saveCustomTree(preset.id, p.tree);
              layout.presetSelect(preset.id);

              if (preset.id !== p.presetId) {
                layout.clearCustomTree(p.presetId);
              }
              useMissionKitStore.getState().clearPendingLayout();
              toast.dismiss("shared-layout");
              toast.success(`Layout saved to ${preset.name}`);
            })
            .catch((err) => toast.error(errorMessage(err) || "Failed to save layout"));
        },
      });
    }
  }

  if (experimental) {
    commands.push({
      id: EXPERIMENTAL_OFF_COMMAND_ID,
      label: "Turn off experimental mode",
      description: "Hides the drawing tools, and stops the engine's experiments",
      icon: FlaskConical,
      category: "configuration",
      holdToConfirm: true,
      action: () => {
        setExperimental(false)
          .then(() => toast.success("Experimental mode off"))
          .catch((err) => toast.error(errorMessage(err) || "Turning off experimental mode failed"));
      },
    });
  }

  return commands;
}
