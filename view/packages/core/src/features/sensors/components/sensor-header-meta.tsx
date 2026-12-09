import { usePulse } from "@hydris/ui/hooks/use-pulse";
import { useThemeColors } from "@hydris/ui/lib/theme";
import { BellOff, TriangleAlert, Wifi } from "lucide-react-native";
import { Text, View } from "react-native";
import Animated from "react-native-reanimated";

import { PinButton } from "../../aware/components/layout/pane-pin-button";
import { usePaneEntity } from "../../aware/pane-entity-context";
import type { ConnectionState, SignalStrength } from "../types";

const SIGNAL_LABELS: Record<ConnectionState, string> & Record<SignalStrength, string> = {
  disconnected: "Disconnected",
  reconnecting: "Reconnecting...",
  connected: "...",
  high: "HIGH",
  med: "MED",
  low: "LOW",
};

function useSignalInfo(
  connectionState: ConnectionState,
  signalStrength: SignalStrength | undefined,
  t: ReturnType<typeof useThemeColors>,
) {
  if (connectionState === "disconnected")
    return { color: t.destructiveRed, label: SIGNAL_LABELS.disconnected };

  if (connectionState === "reconnecting")
    return { color: t.warning, label: SIGNAL_LABELS.reconnecting };

  if (!signalStrength) return { color: t.foreground, label: SIGNAL_LABELS.connected };

  const colorMap: Record<SignalStrength, string> = {
    high: "#22c55e",
    med: "#f59e0b",
    low: t.destructiveRed,
  };

  return { color: colorMap[signalStrength], label: SIGNAL_LABELS[signalStrength] };
}

export function SensorHeaderMeta({
  connectionState,
  signalStrength,
  isSilentMode = false,
  hasSensorError = false,
  textSize,
  iconSize,
}: {
  connectionState: ConnectionState;
  signalStrength?: SignalStrength;
  isSilentMode?: boolean;
  hasSensorError?: boolean;
  textSize: number;
  iconSize: number;
}) {
  const t = useThemeColors();
  const reconnectPulse = usePulse(connectionState === "reconnecting");
  const signal = useSignalInfo(connectionState, signalStrength, t);
  const { entityId: paneEntityId, onPin } = usePaneEntity();

  return (
    <>
      {hasSensorError && (
        <TriangleAlert
          aria-label="Sensor error"
          size={iconSize}
          color={t.destructiveRed}
          strokeWidth={2}
        />
      )}
      {isSilentMode && (
        <BellOff aria-label="Silent mode" size={iconSize} color={t.warning} strokeWidth={2} />
      )}
      <Animated.View style={reconnectPulse} className="flex-row items-center">
        <View className="flex-row items-center" style={{ gap: 4 }}>
          <Wifi aria-hidden size={iconSize} color={signal.color} strokeWidth={2} />
          <Text className="font-sans-semibold text-foreground/70" style={{ fontSize: textSize }}>
            {signal.label}
          </Text>
        </View>
      </Animated.View>
      {onPin ? <PinButton pinned={!!paneEntityId} onPress={onPin} size={iconSize} /> : null}
    </>
  );
}
