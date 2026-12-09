import { useThemeColors } from "@hydris/ui/lib/theme";
import type { TimeWindow } from "@hydris/ui/lib/time-window";
import {
  TimeTrack,
  TimeTrackAxis,
  TimeTrackContent,
  TimeTrackGlyphs,
  TimeTrackGrid,
  TimeTrackIndicator,
  TimeTrackLiveEdge,
  TimeTrackPlayhead,
  TimeTrackRow,
  TimeTrackSpans,
} from "@hydris/ui/time-track";
import { useEffect, useState } from "react";
import type { LayoutChangeEvent } from "react-native";
import { type SharedValue, useSharedValue } from "react-native-reanimated";

import { pressName, useHistoryTrack } from "../../hooks/use-history-track";
import { useHistoryStore } from "../../store/history-store";
import { useSelectionStore } from "../../store/selection-store";
import type { LaneRow } from "../../utils/history-lanes";
import { paintedGlyphs, paintedLayers } from "../../utils/history-paints";
import {
  markerGlyphs,
  nameAction,
  pressTarget,
  shownRows,
  unrecordedLayers,
} from "../../utils/history-scene";
import { HistoryStatus } from "./history-message";
import { HistoryRows, type RowCursor, rowLabelWidth } from "./history-rows";

const NO_ROWS: readonly LaneRow[] = [];

export function HistoryTrack({ preview }: { preview: SharedValue<TimeWindow | null> }) {
  const loadedRows = useHistoryStore((s) => s.lanes?.rows ?? null);
  const openDetectors = useHistoryStore((s) => s.openDetectors);
  const rows = shownRows(loadedRows ?? NO_ROWS, openDetectors);
  const capped = useHistoryStore((s) => s.lanes?.capped ?? null);
  const markers = useHistoryStore((s) => s.markers);
  const recordedFrom = useHistoryStore((s) => s.min);
  const live = useHistoryStore((s) => s.anchor === null);
  const selectedId = useSelectionStore((s) => s.selectedEntityId);
  const show = useHistoryStore((s) => s.show);
  const colors = useThemeColors();
  const [size, setSize] = useState({ width: 0, height: 0 });
  const [cursor, setCursor] = useState<RowCursor>({ key: null, lastIndex: 0 });
  const scrollY = useSharedValue(0);

  useEffect(() => show("rows"), [show]);

  const labelWidth = rowLabelWidth(size.width);

  const track = useHistoryTrack(size.width - labelWidth, (window, press) => {
    const pressed = pressTarget(window, rows, press, labelWidth, scrollY.get());
    const index = rows.findIndex((row) => row.key === pressed.rowKey);

    if (index !== -1) setCursor({ key: pressed.rowKey, lastIndex: index });

    return pressed;
  });

  const hatch = paintedLayers(
    unrecordedLayers({ window: track.window, recordedFrom }, size.height),
    colors,
  );

  const glyphs = paintedGlyphs(markerGlyphs(markers), colors);

  const onLayout = (event: LayoutChangeEvent) => {
    const { width, height } = event.nativeEvent.layout;
    setSize({ width, height });
  };

  return (
    // in a short pane (a phone in landscape) the rows give way down to a strip
    <TimeTrack
      {...track}
      preview={preview}
      startInsetPx={labelWidth}
      className="mx-1 mt-1 min-h-3 flex-1"
      testID="scrubber-track"
    >
      <TimeTrackGrid className="bg-muted-foreground/65" />
      <TimeTrackAxis />
      <TimeTrackRow className="h-3 shrink-0">
        <TimeTrackGlyphs glyphs={glyphs} />
      </TimeTrackRow>
      <TimeTrackContent onLayout={onLayout}>
        <TimeTrackSpans layers={hatch} />
        <HistoryRows
          rows={rows}
          selectedId={selectedId}
          labelWidth={labelWidth}
          scrollY={scrollY}
          cursor={cursor}
          onCursor={setCursor}
          onActivate={(row) => pressName(nameAction(row))}
        />
        <TimeTrackIndicator />
      </TimeTrackContent>
      <TimeTrackPlayhead />
      {live && <TimeTrackLiveEdge />}
      <HistoryStatus
        window={track.window}
        loadedRows={loadedRows && rows.map((row) => row.lane)}
        capped={capped}
      />
    </TimeTrack>
  );
}
