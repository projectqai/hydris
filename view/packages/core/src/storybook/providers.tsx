import { KeyboardProvider } from "@hydris/ui/keyboard";
import type { Decorator } from "@storybook/react-native-web-vite";
import type { ReactNode } from "react";
import { View } from "react-native";
import { SafeAreaProvider } from "react-native-safe-area-context";
import { fn } from "storybook/test";

import { CameraPaneProvider } from "../features/aware/camera-pane-context";
import { useEscapeHandler } from "../features/aware/hooks/use-escape-handler";
import type { PaletteContextValue } from "../features/aware/palette-context";
import { PaletteContext } from "../features/aware/palette-context";
import { PaneEntityProvider } from "../features/aware/pane-entity-context";
import { PIPProvider } from "../features/aware/pip-context";
import type { PlacementContextValue } from "../features/aware/placement-context";
import { PlacementContext } from "../features/aware/placement-context";

export function placement(overrides?: Partial<PlacementContextValue>): PlacementContextValue {
  return {
    enterPlacement: fn().mockName("enterPlacement"),
    canPlace: true,
    ...overrides,
  };
}

export function placementFrom<
  TArgs extends { enterPlacement: PlacementContextValue["enterPlacement"] },
>(): Decorator<TArgs> {
  return (Story, { args }) => (
    <PlacementContext.Provider value={placement({ enterPlacement: args.enterPlacement })}>
      <Story />
    </PlacementContext.Provider>
  );
}

// without these the provider renders nothing until it measures
const METRICS = {
  frame: { x: 0, y: 0, width: 0, height: 0 },
  insets: { top: 0, left: 0, right: 0, bottom: 0 },
};

export function coreProviders(value: PlacementContextValue = placement()): Decorator {
  return (Story) => (
    <SafeAreaProvider initialMetrics={METRICS}>
      <KeyboardProvider>
        <View className="flex-1">
          <PIPProvider>
            <PlacementContext.Provider value={value}>
              <Story />
            </PlacementContext.Provider>
          </PIPProvider>
        </View>
      </KeyboardProvider>
    </SafeAreaProvider>
  );
}

function ScreenEscape({ children }: { children: ReactNode }) {
  useEscapeHandler({
    entityPickerOpen: false,
    closeEntityPicker: () => {},
    widgetPickerOpen: false,
    closeWidgetPicker: () => {},
  });

  return children;
}

export function screenEscape(): Decorator {
  return (Story) => (
    <ScreenEscape>
      <Story />
    </ScreenEscape>
  );
}

export function paneEntity<TArgs extends { onPin: () => void }>(
  entityId?: string,
): Decorator<TArgs> {
  return (Story, { args }) => (
    <PaneEntityProvider entityId={entityId} onPin={args.onPin}>
      <Story />
    </PaneEntityProvider>
  );
}

export function paletteOpener<
  TArgs extends { onOpenPalette: PaletteContextValue["open"] },
>(): Decorator<TArgs> {
  return (Story, { args }) => (
    <PaletteContext.Provider value={{ open: args.onOpenPalette }}>
      <Story />
    </PaletteContext.Provider>
  );
}

export function cameraInPane(cameraId: string): Decorator {
  return (Story) => (
    <CameraPaneProvider isInPane={(id) => id === cameraId}>
      <Story />
    </CameraPaneProvider>
  );
}
