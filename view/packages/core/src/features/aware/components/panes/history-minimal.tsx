import { useThemeColors } from "@hydris/ui/lib/theme";
import { FADE_LOCATIONS, fadeColors } from "@hydris/ui/scroll-shadow";
import {
  TimeTrack,
  TimeTrackContent,
  TimeTrackGlyphs,
  TimeTrackIndicator,
  TimeTrackLiveEdge,
  TimeTrackPlayhead,
  TimeTrackRow,
  TimeTrackSpans,
} from "@hydris/ui/time-track";
import { HistoryEventKind } from "@projectqai/proto/history";
import { LinearGradient } from "expo-linear-gradient";
import { useState } from "react";
import type { LayoutChangeEvent } from "react-native";
import { View } from "react-native";
import type { EdgeInsets } from "react-native-safe-area-context";

import { useHistoryTrack } from "../../hooks/use-history-track";
import { useHistoryStore } from "../../store/history-store";
import { paintedGlyphs, paintedLayers } from "../../utils/history-paints";
import { markerGlyphs, stripBlocks } from "../../utils/history-scene";
import { HistoryLive, HistoryRecord, HistorySync } from "./history-controls";
import { HistoryStripMessage } from "./history-message";

export const MINIMAL_MAX_PX = 72;

// the strip's padding and rows below add up to this
export const STRIP_PX = 36;

const MARKS = new Set([
  HistoryEventKind.HistoryEventKindAlert,
  HistoryEventKind.HistoryEventKindLate,
]);

const BLOCK_PX = 5;

const FROM_LEFT = { start: { x: 0, y: 0 }, end: { x: 1, y: 0 } };
const FROM_RIGHT = { start: { x: 1, y: 0 }, end: { x: 0, y: 0 } };

export function HistoryMinimal({ insets }: { insets: EdgeInsets }) {
  const colors = useThemeColors();
  const bars = useHistoryStore((s) => s.bars);
  const markers = useHistoryStore((s) => s.markers);
  const bucketMs = useHistoryStore((s) => s.bucketMs);
  const live = useHistoryStore((s) => s.anchor === null);
  const [width, setWidth] = useState(0);
  const track = useHistoryTrack(width);

  const glyphs = paintedGlyphs(
    markerGlyphs(markers.filter((marker) => MARKS.has(marker.kind))),
    colors,
  );

  const blocks = paintedLayers(stripBlocks(bars, bucketMs, BLOCK_PX), colors);
  const fade = fadeColors(colors.background);

  const onLayout = (event: LayoutChangeEvent) => setWidth(event.nativeEvent.layout.width);

  return (
    <View className="flex-1 flex-row items-start" testID="history-minimal">
      <TimeTrack {...track} className="mx-1 flex-1 pt-3 pb-1.5" testID="scrubber-track">
        <TimeTrackRow className="h-2.5 shrink-0">
          <TimeTrackGlyphs glyphs={glyphs} />
        </TimeTrackRow>
        <TimeTrackContent onLayout={onLayout} className="mt-[3px] h-[5px] min-h-0 flex-none">
          <TimeTrackSpans layers={blocks} />
          <TimeTrackIndicator />
        </TimeTrackContent>
        <LinearGradient
          pointerEvents="none"
          colors={fade}
          locations={FADE_LOCATIONS}
          {...FROM_LEFT}
          className="absolute top-0 bottom-0 left-0 w-24"
        />
        {!track.follow && (
          <LinearGradient
            pointerEvents="none"
            colors={fade}
            locations={FADE_LOCATIONS}
            {...FROM_RIGHT}
            className="absolute top-0 right-0 bottom-0 w-24"
          />
        )}
        <TimeTrackPlayhead />
        {live && <TimeTrackLiveEdge />}
        <HistoryStripMessage />
      </TimeTrack>
      <View className="flex-row gap-0.5 pt-3 pr-3" style={{ marginRight: insets.right }}>
        <HistorySync />
        <HistoryRecord />
        <HistoryLive />
      </View>
    </View>
  );
}
