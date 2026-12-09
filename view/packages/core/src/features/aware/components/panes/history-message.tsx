import { useThemeColors } from "@hydris/ui/lib/theme";
import type { TimeWindow } from "@hydris/ui/lib/time-window";
import { Text, View } from "react-native";
import { useShallow } from "zustand/react/shallow";

import { useHistoryStore, useRecorderStatus } from "../../store/history-store";
import type { Lane, LanesCapped } from "../../utils/history-lanes";
import { ROW_COLORS } from "../../utils/history-paints";
import {
  AFFILIATION_LABELS,
  legendKey,
  timelineMessage,
  windowView,
} from "../../utils/history-scene";

function useHistoryHealth() {
  const history = useHistoryStore(
    useShallow((s) => ({
      available: s.available,
      error: s.error,
      lanesError: s.lanesError,
      snapshotCapped: s.snapshotCapped,
    })),
  );

  const paused = useRecorderStatus()?.paused ?? false;

  return { ...history, paused };
}

function HistoryChip({ testID, children }: { testID: string; children: React.ReactNode }) {
  return (
    <View
      testID={testID}
      className="bg-background border-border-subtle h-7 max-w-full flex-row items-center gap-3 overflow-hidden rounded-md border px-3 shadow-lg"
    >
      {children}
    </View>
  );
}

function MessageText({ message }: { message: string }) {
  return (
    <Text className="text-12 text-muted-foreground" numberOfLines={1}>
      {message}
    </Text>
  );
}

function Legend({ window, rows }: { window: TimeWindow; rows: readonly Lane[] }) {
  const colors = useThemeColors();
  const key = legendKey(window, rows);

  if (key.length === 0) return null;

  return (
    <HistoryChip testID="history-legend">
      {key.map((status) => (
        <View key={status} className="flex-row items-center gap-1.5">
          <View
            className="size-2 rounded-sm"
            style={{ backgroundColor: colors[ROW_COLORS[status]] }}
          />
          <Text className="text-12 text-muted-foreground" numberOfLines={1}>
            {AFFILIATION_LABELS[status]}
          </Text>
        </View>
      ))}
    </HistoryChip>
  );
}

export function HistoryStatus({
  window,
  loadedRows,
  capped,
}: {
  window: TimeWindow;
  loadedRows: readonly Lane[] | null;
  capped: LanesCapped | null;
}) {
  const health = useHistoryHealth();

  const answers = useHistoryStore(
    useShallow((s) => ({
      bars: s.bars,
      bucketMs: s.bucketMs,
      barsFor: s.barsFor,
      lanesFor: s.lanesFor,
    })),
  );

  const follows = useHistoryStore((s) => s.follows);
  const view = windowView({ ...window, follows }, { ...answers, rows: loadedRows, capped });
  const message = timelineMessage(view, health);

  return (
    <View pointerEvents="none" className="absolute right-0 bottom-9 left-0 items-center px-2">
      {message !== null ? (
        <HistoryChip testID="timeline-message">
          <MessageText message={message} />
        </HistoryChip>
      ) : (
        loadedRows && view.rowsKnown && <Legend window={window} rows={loadedRows} />
      )}
    </View>
  );
}

const UNKNOWN_VIEW = { recorded: null, drawn: null, incomplete: null } as const;

export function HistoryStripMessage() {
  const health = useHistoryHealth();
  const message = timelineMessage(UNKNOWN_VIEW, { ...health, lanesError: null });

  if (message === null) return null;

  return (
    <View pointerEvents="none" className="absolute inset-x-0 top-1.5 items-center px-2">
      <HistoryChip testID="timeline-message">
        <MessageText message={message} />
      </HistoryChip>
    </View>
  );
}
