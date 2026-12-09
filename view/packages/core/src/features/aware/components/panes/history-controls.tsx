import { ClipView } from "@hydris/clip-view";
import { usePulse } from "@hydris/ui/hooks/use-pulse";
import { useThemeColors } from "@hydris/ui/lib/theme";
import { fmtAgo, fmtClock, fmtSpan, nextAgoChange } from "@hydris/ui/lib/time-format";
import { cn } from "@hydris/ui/lib/utils";
import { HistoryTimeline } from "@projectqai/proto/history";
import { ChevronLeft, ChevronRight, Download, Pause, Play } from "lucide-react-native";
import { use } from "react";
import { Pressable, Text, View } from "react-native";
import Animated from "react-native-reanimated";
import type { EdgeInsets } from "react-native-safe-area-context";
import { useShallow } from "zustand/react/shallow";

import { getEntityName } from "../../../../lib/api/use-track-utils";
import { formatBytes } from "../../../../lib/format-bytes";
import { useNowSinceMs } from "../../../../lib/use-now-since";
import { PaletteContext } from "../../palette-context";
import { useEntityStore } from "../../store/entity-store";
import { exportHistory } from "../../store/history-export-store";
import { useHistoryStore, useRecorderStatus } from "../../store/history-store";
import { useSelectionStore } from "../../store/selection-store";
import { MARKER_LABELS, markerNear } from "../../utils/history-markers";
import { SPEEDS, WINDOWS } from "../../utils/history-playback";
import { useSyncStatus } from "../video-stream/use-sync-status";
import { syncLabel, TIMELINE_LABELS } from "./sync-label";

function Tool({
  onPress,
  label,
  children,
  testID,
  disabled,
  active,
}: {
  onPress: () => void;
  label: string;
  children: React.ReactNode;
  testID?: string;
  disabled?: boolean;
  active?: boolean;
}) {
  return (
    <Pressable
      onPress={onPress}
      disabled={disabled}
      accessibilityRole="button"
      accessibilityLabel={label}
      accessibilityState={{ disabled }}
      testID={testID}
      className={cn(
        "h-6 min-w-6 flex-row items-center justify-center gap-1 rounded px-1",
        active ? "bg-surface-overlay/12" : "hover:bg-surface-overlay/8",
      )}
    >
      {children}
    </Pressable>
  );
}

// its own component, so a zoom renders this alone and not the whole row
function WindowTool() {
  const windowId = useHistoryStore((s) => s.windowId);
  const span = useHistoryStore((s) => s.range?.span ?? null);
  const setWindow = useHistoryStore((s) => s.setWindow);
  const label = span !== null ? fmtSpan(span) : windowId;

  const next =
    span !== null
      ? (WINDOWS.find((w) => w.ms > span) ?? WINDOWS[WINDOWS.length - 1]!)
      : WINDOWS[(WINDOWS.findIndex((w) => w.id === windowId) + 1) % WINDOWS.length]!;

  return (
    <Tool onPress={() => setWindow(next.id)} label={`${label} timeline window`}>
      <Text className="text-10 text-muted-foreground font-mono">{label}</Text>
    </Tool>
  );
}

function recLabel(recorder: { paused: boolean } | null | undefined) {
  if (!recorder) return "Rec, recorder state unknown";

  return recorder.paused ? "Rec, resume recording" : "Rec, stop recording";
}

export function HistoryRecord() {
  const t = useThemeColors();
  const toggleRecording = useHistoryStore((s) => s.toggleRecording);
  const recorder = useRecorderStatus();
  const recording = recorder?.paused === false;
  const pulse = usePulse(recording);

  return (
    <Tool
      onPress={() => void toggleRecording()}
      label={recLabel(recorder)}
      disabled={!recorder}
      testID="scrubber-record"
    >
      <ClipView>
        <Animated.View style={pulse}>
          <View
            className={cn("size-2 rounded-full", recording && "bg-red-foreground")}
            // the muted icon colour has no class
            style={recording ? undefined : { backgroundColor: t.iconMuted }}
          />
        </Animated.View>
      </ClipView>
      <Text
        className={cn(
          "text-10 font-sans-medium uppercase",
          recording ? "text-foreground" : "text-muted-foreground",
        )}
      >
        Rec
      </Text>
    </Tool>
  );
}

export function HistoryLive() {
  const t = useThemeColors();
  const live = useHistoryStore((s) => s.anchor === null);
  const goLive = useHistoryStore((s) => s.goLive);

  return (
    <Tool onPress={goLive} label="Back to live" testID="scrubber-live">
      <View
        className={cn("size-1.5 rounded-full", live && "bg-active-green")}
        style={live ? undefined : { backgroundColor: t.iconMuted }}
      />
      <Text
        className={cn(
          "text-10 font-sans-medium uppercase",
          live ? "text-foreground" : "text-muted-foreground",
        )}
      >
        Live
      </Text>
    </Tool>
  );
}

export function HistorySync() {
  const timeline = useHistoryStore((s) => s.timeline);
  const live = useHistoryStore((s) => s.anchor === null);
  const setTimeline = useHistoryStore((s) => s.setTimeline);

  const syncStatus = useSyncStatus();
  const sync = syncLabel(timeline, syncStatus.delayMs, !live, syncStatus.latencies);

  const otherTimeline =
    timeline === HistoryTimeline.HistoryTimelineFresh
      ? HistoryTimeline.HistoryTimelineAccepted
      : HistoryTimeline.HistoryTimelineFresh;

  return (
    <Tool
      onPress={() => setTimeline(otherTimeline)}
      label={`${sync.text}; switch to ${TIMELINE_LABELS[otherTimeline]}`}
      active={timeline !== HistoryTimeline.HistoryTimelineFresh}
      testID="scrubber-timeline"
    >
      <Text
        className={cn(
          "text-10 font-mono",
          sync.stalled ? "text-red-foreground italic" : "text-muted-foreground",
        )}
      >
        {sync.text}
      </Text>
    </Tool>
  );
}

export function HistoryControls({ insets }: { insets: EdgeInsets }) {
  const t = useThemeColors();
  const palette = use(PaletteContext);

  const historyAt = useEntityStore((s) => s.historyAt);

  const history = useHistoryStore(
    useShallow((s) => ({
      live: s.anchor === null,
      playing: s.anchor?.paused === false,
      // kept only until one is served. Under a drag it moves every frame, but the map has one by then.
      asked: historyAt === null ? (s.anchor?.recAt ?? null) : null,
      markers: s.markers,
      bucketMs: s.bucketMs,
      speed: s.speed,
      error: s.error,
      seekError: s.seekError,
      togglePlay: s.togglePlay,
      setSpeed: s.setSpeed,
      stepEvent: s.stepEvent,
    })),
  );

  const recorder = useRecorderStatus();
  const paused = recorder?.paused ?? false;
  const selectedId = useSelectionStore((s) => s.selectedEntityId);
  const selected = useEntityStore((s) => (selectedId ? s.entities.get(selectedId) : undefined));
  const { live, playing } = history;
  const shown = historyAt ?? history.asked;
  const now = useNowSinceMs(shown ?? undefined, nextAgoChange);

  const near =
    shown === null ? null : markerNear(history.markers, shown, Math.max(history.bucketMs, 2000));

  const speedIdx = SPEEDS.indexOf(history.speed);
  const icon = { size: 13, strokeWidth: 2, color: t.controlFg };

  const storage = history.error
    ? [`history unavailable: ${history.error}`]
    : [
        recorder && `${formatBytes(recorder.bytes)} / ${formatBytes(recorder.budget)}`,
        paused && "recording stopped",
        recorder && recorder.dropped > 0 && `${recorder.dropped} dropped`,
      ].filter(Boolean);

  return (
    // floats over the bottom of the rows, so a press between the controls reaches them
    <View
      pointerEvents="box-none"
      className="absolute flex-row items-center gap-0.5 px-3 py-0.5"
      style={{ left: insets.left, right: insets.right, bottom: insets.bottom }}
    >
      <Tool onPress={history.togglePlay} label={playing ? "Pause" : "Play"}>
        {playing ? <Pause {...icon} /> : <Play {...icon} />}
      </Tool>
      <Tool
        onPress={() => history.setSpeed(SPEEDS[(speedIdx + 1) % SPEEDS.length]!)}
        label={`${history.speed}× playback speed`}
      >
        <Text className="text-10 text-muted-foreground font-mono">{history.speed}×</Text>
      </Tool>
      <Tool onPress={() => history.stepEvent(-1)} label="Previous event">
        <ChevronLeft {...icon} />
      </Tool>
      <Tool onPress={() => history.stepEvent(1)} label="Next event">
        <ChevronRight {...icon} />
      </Tool>
      <Text
        className={cn(
          "text-11 ml-1 min-w-0 flex-1 font-mono",
          live ? "text-muted-foreground" : "text-foreground",
        )}
        numberOfLines={1}
        pointerEvents="none"
        testID="scrubber-time"
      >
        {shown === null ? (
          ["live", ...storage].join(" · ")
        ) : (
          <>
            {fmtClock(shown, now)}
            <Text className="text-muted-foreground"> {fmtAgo(now - shown)}</Text>
          </>
        )}
        {!live && history.seekError && (
          <Text className="text-muted-foreground">
            {"  "}
            Could not show {fmtClock(history.seekError.at, now)}: {history.seekError.reason}
          </Text>
        )}
        {!live && near && (
          <Text className="text-foreground">
            {"  "}
            {MARKER_LABELS[near.kind]} · {near.label}
          </Text>
        )}
        {selectedId && (
          <Text className="text-blue-foreground">
            {"  "}
            {selected ? getEntityName(selected) : selectedId}
          </Text>
        )}
      </Text>
      <HistorySync />
      <WindowTool />
      <Tool
        // on web this click is what lets the save dialog open
        onPress={() => void exportHistory(() => palette.open({ kind: "history-export" }))}
        label="Export history"
      >
        <Download {...icon} />
      </Tool>
      <HistoryRecord />
      <HistoryLive />
    </View>
  );
}
