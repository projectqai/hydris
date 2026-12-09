import { useRef, useState } from "react";
import { Platform, Pressable, Text, View } from "react-native";

import { useExperimental } from "../../store/experimental";
import { useVersionLabel } from "../../store/version-store";

const TAPS = 7;
const TAP_GAP_MS = 2000;
const COUNTDOWN_AT_TAPS_LEFT = 3;

const LABEL_CLASS = "text-muted-foreground font-mono text-[10px] leading-none select-none";

// A finger can't hit the 10px label reliably, so on touch the whole left side of the footer takes the taps.
const TARGET_CLASS =
  Platform.OS === "web"
    ? "flex-row items-center gap-2"
    : "-ml-4 flex-1 flex-row items-center gap-2 self-stretch pl-4";

export function VersionFooter({ onToggle }: { onToggle: (enable: boolean) => void }) {
  const label = useVersionLabel();
  const on = useExperimental();
  const [taps, setTaps] = useState(0);
  const pause = useRef<ReturnType<typeof setTimeout>>(undefined);

  if (!label) return <View />;

  const onPress = () => {
    clearTimeout(pause.current);

    if (taps + 1 < TAPS) {
      setTaps(taps + 1);
      pause.current = setTimeout(() => setTaps(0), TAP_GAP_MS);

      return;
    }

    setTaps(0);
    onToggle(!on);
  };

  const left = TAPS - taps;

  return (
    <Pressable onPress={onPress} accessibilityLabel={label} className={TARGET_CLASS}>
      <Text className={LABEL_CLASS}>{on ? `${label} · EXPERIMENTAL` : label}</Text>
      {taps > 0 && left <= COUNTDOWN_AT_TAPS_LEFT && (
        <Text className={LABEL_CLASS}>{left} more</Text>
      )}
    </Pressable>
  );
}
