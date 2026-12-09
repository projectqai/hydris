import { useKeyboardShortcut } from "@hydris/ui/keyboard";
import { Platform } from "react-native";

import { usePIPContext } from "../pip-context";
import {
  type MapModeState,
  selectIsCustomizing,
  selectIsPlacing,
  selectSwapSourceId,
  useMapModeStore,
} from "../store/map-mode-store";
import { useSelectionStore } from "../store/selection-store";
import { closeMapMenus, hasOpenMapMenu } from "./map-menu-escape";

export type EscapeSnapshot = {
  entityPickerOpen: boolean;
  widgetPickerOpen: boolean;
  mapMenuOpen: boolean;
  map: MapModeState;
  pipOpen: boolean;
  selectedEntityId: string | null;
  viewedEntityId: string | null;
};

export const ESCAPE_ORDER = [
  ["entity-picker", (s: EscapeSnapshot) => s.entityPickerOpen],
  ["widget-picker", (s: EscapeSnapshot) => s.widgetPickerOpen],
  ["map-menu", (s: EscapeSnapshot) => s.mapMenuOpen],
  ["placement", (s: EscapeSnapshot) => selectIsPlacing(s.map)],
  ["edit", (s: EscapeSnapshot) => s.map.mode.kind === "edit"],
  ["path", (s: EscapeSnapshot) => s.map.mode.kind === "range" || s.map.mode.kind === "drawing"],
  ["bullseye-placing", (s: EscapeSnapshot) => s.map.mode.kind === "bullseye"],
  ["swap", (s: EscapeSnapshot) => selectSwapSourceId(s.map) !== null],
  ["customize", (s: EscapeSnapshot) => selectIsCustomizing(s.map)],
  ["placed-bullseye", (s: EscapeSnapshot) => s.map.bullseye !== null],
  ["pip", (s: EscapeSnapshot) => s.pipOpen],
  ["selection", (s: EscapeSnapshot) => s.selectedEntityId !== null],
  ["viewed", (s: EscapeSnapshot) => s.viewedEntityId !== null],
] as const satisfies readonly (readonly [string, (s: EscapeSnapshot) => boolean])[];

export type EscapeStep = (typeof ESCAPE_ORDER)[number][0];

export function resolveEscape(snapshot: EscapeSnapshot): EscapeStep | null {
  for (const [step, holds] of ESCAPE_ORDER) {
    if (holds(snapshot)) return step;
  }

  return null;
}

export function useEscapeHandler({
  entityPickerOpen,
  closeEntityPicker,
  widgetPickerOpen,
  closeWidgetPicker,
}: {
  entityPickerOpen: boolean;
  closeEntityPicker: () => void;
  widgetPickerOpen: boolean;
  closeWidgetPicker: () => void;
}) {
  const { windows, closeAllPIP } = usePIPContext();

  useKeyboardShortcut(
    "Escape",
    () => {
      const map = useMapModeStore.getState();
      const selection = useSelectionStore.getState();

      const actions: Record<EscapeStep, () => void> = {
        "entity-picker": closeEntityPicker,
        "widget-picker": closeWidgetPicker,
        "map-menu": closeMapMenus,
        placement: () => map.exit("placement"),
        edit: () => map.exit("edit"),
        path: () => map.exit(),
        "bullseye-placing": () => map.exit("bullseye"),
        swap: map.clearSwapSource,
        customize: () => map.exit("customize"),
        "placed-bullseye": map.clearBullseye,
        pip: closeAllPIP,
        selection: () => selection.select(null),
        viewed: () => selection.clearSelection(),
      };

      const step = resolveEscape({
        entityPickerOpen,
        widgetPickerOpen,
        mapMenuOpen: hasOpenMapMenu(),
        map,
        pipOpen: windows.length > 0,
        selectedEntityId: selection.selectedEntityId,
        viewedEntityId: selection.viewedEntityId,
      });

      if (step) actions[step]();

      // web takes Escape even when nothing is left to close, Android lets that back press leave the app
      return step !== null || Platform.OS === "web";
    },
    { priority: 100 },
  );
}
