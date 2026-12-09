import { usePulse } from "@hydris/ui/hooks/use-pulse";
import { useThemeColors } from "@hydris/ui/lib/theme";
import { cn } from "@hydris/ui/lib/utils";
import { useMeasuredScale } from "@hydris/ui/lib/widget-scale";
import { Tile, TileContent } from "@hydris/ui/tile";
import { Lock } from "lucide-react-native";
import type { PropsWithChildren } from "react";
import { Text, View } from "react-native";
import Animated from "react-native-reanimated";

import { RecordedFooter } from "../../aware/components/recorded-footer";
import type { CardStatus } from "../types";
import { BASE, ScaleContext } from "./scale-context";
import { VignetteGlow } from "./vignette-glow";

type SensorCardProps = PropsWithChildren<{
  status?: CardStatus;
  glowColor?: string;
  glowIntensity?: number;
  isLocked?: boolean;
}>;

const STATUS_LABELS: Record<CardStatus, string | null> = {
  normal: null,
  alarm: "Alarm",
  cooldown: "Cooldown",
  disconnected: "Disconnected",
};

export function SensorCard({
  children,
  status = "normal",
  glowColor,
  glowIntensity = 0,
  isLocked = false,
}: SensorCardProps) {
  const t = useThemeColors();
  const pulseStyle = usePulse(status === "disconnected");
  const { scale, onLayout } = useMeasuredScale();
  const statusLabel = STATUS_LABELS[status];

  return (
    <Animated.View style={[{ flex: 1 }, pulseStyle]} onLayout={onLayout}>
      <Tile
        className={cn(
          status === "alarm" && "border-red",
          status === "cooldown" && "border-warning",
          status === "disconnected" && "border-red/50",
        )}
      >
        {statusLabel && <Text className="sr-only">{statusLabel}</Text>}
        {glowColor && glowIntensity > 0 ? (
          <VignetteGlow color={glowColor} intensity={glowIntensity} />
        ) : null}
        <ScaleContext.Provider value={scale}>
          <TileContent>{children}</TileContent>
        </ScaleContext.Provider>
        <RecordedFooter />
        {isLocked && (
          <View className="bg-background/95 pointer-events-none absolute inset-0 items-center justify-center">
            <Lock size={Math.round(36 * scale.body)} color={t.foreground} strokeWidth={1.25} />
            <Text
              className="font-sans-semibold text-foreground mt-2 uppercase"
              style={{ fontSize: Math.max(10, Math.round(BASE.smallText * scale.body)) }}
            >
              Locked
            </Text>
          </View>
        )}
      </Tile>
    </Animated.View>
  );
}
