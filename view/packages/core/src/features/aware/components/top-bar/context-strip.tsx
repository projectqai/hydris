import { useThemeColors } from "@hydris/ui/lib/theme";
import { cn } from "@hydris/ui/lib/utils";
import { format } from "date-fns";
import { formatInTimeZone } from "date-fns-tz";
import { Server, ServerOff } from "lucide-react-native";
import { useEffect } from "react";
import { Pressable, Text, View } from "react-native";

import { useClock } from "../../../../lib/use-clock";
import { selectIsConnected, selectStreamError, useEntityStore } from "../../store/entity-store";
import { useHistoryStore, useRecorderStatus } from "../../store/history-store";
import { Inset } from "./inset";
import { storagePercent } from "./storage-percent";

function ConnectionIndicator() {
  const t = useThemeColors();
  const isConnected = useEntityStore(selectIsConnected);
  const error = useEntityStore(selectStreamError);

  const isDisconnected = !!error;
  const Icon = isDisconnected ? ServerOff : Server;
  const color = isDisconnected
    ? "rgb(239, 68, 68)"
    : isConnected
      ? t.activeGreen
      : "rgb(251, 191, 36)";
  const label = isDisconnected ? "Disconnected" : isConnected ? "Connected" : "Connecting";

  return (
    <View role="status" accessible accessibilityLabel={label} className="flex-row items-center">
      <Icon aria-hidden size={15} strokeWidth={1.8} color={color} />
    </View>
  );
}

/**
 * The recorder, as its metrics say: a red dot while it records (grey when stopped) and how much of
 * its storage is used. Hidden while history is disabled or unreachable, or the recorder publishes
 * no metrics.
 */
export function RecorderIndicator({ onOpenTimeline }: { onOpenTimeline?: () => void }) {
  const t = useThemeColors();
  const available = useHistoryStore((s) => s.available);
  const recorder = useRecorderStatus();
  const show = useHistoryStore((s) => s.show);
  useEffect(() => show("indicator"), [show]);

  if (!available || !recorder) return null;

  const pct = storagePercent(recorder.bytes, recorder.budget);
  const state = recorder.paused ? "Recording stopped" : "Recording";
  const label = `${state}, ${pct}% of storage used${onOpenTimeline ? ", open timeline" : ""}`;

  return (
    <Pressable
      role="button"
      accessibilityLabel={label}
      onPress={onOpenTimeline}
      disabled={!onOpenTimeline}
      testID="recorder-indicator"
      className="outline-none hover:opacity-80 active:opacity-70"
    >
      <Inset>
        <View className="flex-row items-center gap-1.5">
          <View
            aria-hidden
            testID="recorder-dot"
            className={cn("size-2 rounded-full", !recorder.paused && "bg-red-foreground")}
            // the muted icon colour has no class
            style={recorder.paused ? { backgroundColor: t.iconMuted } : undefined}
          />
          <Text
            className="text-13 text-on-surface/70 font-mono"
            // the dot tells it is stopped, so the number stays legible
            style={{ fontVariant: ["tabular-nums"] }}
          >
            {pct}%
          </Text>
        </View>
      </Inset>
    </Pressable>
  );
}

export function ContextStrip({
  showConnection = true,
  onOpenTimeline,
}: {
  showConnection?: boolean;
  onOpenTimeline?: () => void;
}) {
  const time = useClock();

  const localTime = format(time, "HH:mm:ss");
  const zuluTime = formatInTimeZone(time, "UTC", "HH:mm:ss");
  const date = format(time, "dd MMM");

  return (
    <View className="flex-row items-stretch gap-1.5">
      <Inset>
        <View
          role="group"
          accessible
          accessibilityLabel={`Local time ${localTime}`}
          className="flex-row items-baseline gap-0.5"
        >
          <Text
            className="text-13 text-on-surface/70 font-mono"
            style={{ fontVariant: ["tabular-nums"], letterSpacing: -0.3 }}
          >
            {localTime}
          </Text>
          <Text aria-hidden className="text-9 text-on-surface/70 font-mono">
            L
          </Text>
        </View>

        <View className="bg-surface-overlay/15 h-3.5 w-px" />

        <View
          role="group"
          accessible
          accessibilityLabel={`Zulu time ${zuluTime}`}
          className="flex-row items-baseline gap-0.5"
        >
          <Text
            className="text-13 text-on-surface/70 font-mono"
            style={{ fontVariant: ["tabular-nums"], letterSpacing: -0.3 }}
          >
            {zuluTime}
          </Text>
          <Text aria-hidden className="text-9 text-on-surface/70 font-mono">
            Z
          </Text>
        </View>

        <View className="bg-surface-overlay/15 h-3.5 w-px" />

        <Text
          accessibilityLabel={`Date ${date}`}
          className="text-13 text-on-surface/70 font-mono uppercase"
          style={{ letterSpacing: 1 }}
        >
          {date}
        </Text>
      </Inset>

      {showConnection && (
        <>
          <Inset>
            <ConnectionIndicator />
          </Inset>
          <RecorderIndicator onOpenTimeline={onOpenTimeline} />
        </>
      )}
    </View>
  );
}
