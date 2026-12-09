import { Card, type CardVariant } from "@hydris/ui/card";
import type { PaletteAction } from "@hydris/ui/command-palette/palette-reducer";
import { ControlButton } from "@hydris/ui/controls";
import { cn } from "@hydris/ui/lib/utils";
import { Text, View } from "react-native";
import Animated, { FadeIn } from "react-native-reanimated";
import { create } from "zustand";

import { errorMessage } from "../../../../../lib/api/error-message";
import { setExperimental, useExperimental } from "../../../store/experimental";
import { BUTTON_LABEL_CLASS, WizardHeader } from "./setup-view";

const LINE_MS = 140;

const OFF_HINT = "Turn off: Commands › Turn off experimental mode, or tap the version 7 times";

const TONE_CLASS = {
  plain: "text-foreground",
  muted: "text-muted-foreground",
  active: "text-success-foreground",
  failed: "text-red-foreground",
};

type Line = { text: string; tone: keyof typeof TONE_CLASS };

const SWITCHED: Record<"on" | "off", Line[]> = {
  on: [
    { text: "experimental mode on", tone: "active" },
    { text: "+ drawing tools", tone: "plain" },
    { text: "+ range & bearing circle", tone: "plain" },
    { text: "+ engine: moxgo, webcam", tone: "plain" },
  ],
  off: [
    { text: "experimental mode off", tone: "plain" },
    { text: "standard mode", tone: "active" },
  ],
};

// The outcome of the latest switch, read by the log screen. A refusal that arrives after the screen
// closed lands here and is cleared by the next switch.
const useSwitchError = create<{ error: string | null }>(() => ({ error: null }));

let latestSwitch = 0;

export function switchExperimental(enable: boolean, dispatch: React.Dispatch<PaletteAction>) {
  const thisSwitch = ++latestSwitch;

  useSwitchError.setState({ error: null });
  dispatch({ type: "push", mode: { kind: "experimental", enable } });

  setExperimental(enable).catch((err: unknown) => {
    if (thisSwitch !== latestSwitch) return;

    useSwitchError.setState({ error: errorMessage(err) || String(err) });
  });
}

export function ExperimentalView({
  enable,
  dispatch,
}: {
  enable: boolean;
  dispatch: React.Dispatch<PaletteAction>;
}) {
  const error = useSwitchError((state) => state.error);
  const done = useExperimental() === enable && !error;

  let lines: Line[] = [{ text: "…", tone: "muted" }];
  let variant: CardVariant = "default";

  if (error) {
    lines = [{ text: `[fail] ${error}`, tone: "failed" }];
  } else if (done) {
    lines = SWITCHED[enable ? "on" : "off"];
    variant = "success";
  }

  const close = () => dispatch({ type: "pop" });

  return (
    // the last taps that opened this land on it, and would select its text
    <View className="flex-1 select-none">
      <WizardHeader stepTitle="Experimental mode" onClose={close} />
      <View className="flex-1 items-center justify-center px-4 py-6">
        <View className="w-full max-w-[522px]" accessibilityLiveRegion="polite">
          <Card variant={variant} className="grow-0 gap-2 p-4">
            <Text className="text-foreground font-mono text-xs">
              <Text className="text-muted-foreground">$ </Text>
              {`hydris --experimental ${enable ? "on" : "off"}`}
            </Text>
            {lines.map((line, i) => (
              <Animated.View key={`${i}-${line.text}`} entering={FadeIn.delay((i + 1) * LINE_MS)}>
                <View className="flex-row items-center gap-2">
                  {line.tone === "active" && (
                    <View className="bg-active-green size-1.5 rounded-full" />
                  )}
                  <Text className={cn("flex-1 font-mono text-xs", TONE_CLASS[line.tone])}>
                    {line.text}
                  </Text>
                </View>
              </Animated.View>
            ))}
          </Card>
        </View>
      </View>
      <View className="flex-row items-center gap-3 px-4 py-3">
        <Text className="text-muted-foreground flex-1 font-mono text-xs">
          {done && enable ? OFF_HINT : ""}
        </Text>
        <ControlButton
          onPress={close}
          label="Done"
          variant={done ? "success" : "default"}
          size="sm"
          labelClassName={BUTTON_LABEL_CLASS}
          accessibilityLabel="Done"
        />
      </View>
    </View>
  );
}
