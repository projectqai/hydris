import { type ThemeColors, useThemeColors } from "@hydris/ui/lib/theme";
import { cn } from "@hydris/ui/lib/utils";
import { FADE_LOCATIONS, fadeColors, ScrollShadow } from "@hydris/ui/scroll-shadow";
import { type TimeTrackLayer, TimeTrackSpans, useTimeTrackScroll } from "@hydris/ui/time-track";
import { LinearGradient } from "expo-linear-gradient";
import { ChevronRight } from "lucide-react-native";
import { memo, useCallback, useEffect, useRef, useState } from "react";
import type { ListRenderItemInfo } from "react-native";
import { FlatList, Platform, StyleSheet, Text, View } from "react-native";
import { GestureDetector } from "react-native-gesture-handler";
import { type SharedValue, useAnimatedRef, useScrollOffset } from "react-native-reanimated";

import { formatTaxonomyKey } from "../../../../lib/api/use-track-utils";
import { useEntityStore } from "../../store/entity-store";
import type { Interval, Lane } from "../../utils/history-lanes";
import { paintedLayers } from "../../utils/history-paints";
import { pickedSpans, ROW_PX, rowLayers, type ShownRow } from "../../utils/history-scene";

// behind a row's name, solid for the first half, then an eased fade into the track
const LABEL_FADE_LOCATIONS: readonly [number, number, ...number[]] = [
  0,
  0.5 + FADE_LOCATIONS[0] * 0.5,
  ...FADE_LOCATIONS.slice(1).map((location) => 0.5 + location * 0.5),
];

// the last row scrolls clear of the fade and the controls over the bottom
const LIST_END_PX = 48;

const ACROSS = { start: { x: 0, y: 0 }, end: { x: 1, y: 0 } };

// a name the map can fly to stands out from one it cannot, the selected one most
const NAME_COLOR = {
  selected: "text-foreground",
  onMap: "text-foreground/90",
  offMap: "text-muted-foreground",
} as const;

// the stripe on every other row, the foreground at this opacity as light as the 4% surface overlay
// in both themes
const STRIPE_OPACITY = 0.046;

const NO_LAYERS: readonly TimeTrackLayer[] = [];

type PaintedRow = {
  picked: readonly Interval[] | null;
  colors: ThemeColors;
  layers: readonly TimeTrackLayer[];
};

// a row's layers stay one array until the row or its look changes, so its drawing is kept
const PAINTED_ROWS = new WeakMap<Lane, PaintedRow>();

let paintedStripes: {
  count: number;
  colors: ThemeColors;
  layers: readonly TimeTrackLayer[];
} | null = null;

function rowPaint(lane: Lane, picked: readonly Interval[] | null, colors: ThemeColors) {
  const held = PAINTED_ROWS.get(lane);

  if (held?.picked === picked && held.colors === colors) return held.layers;

  const layers = paintedLayers(rowLayers(lane, picked), colors);
  PAINTED_ROWS.set(lane, { picked, colors, layers });

  return layers;
}

// the stripe on every other row, as one drawing that changes only with the number of rows
function stripePaint(count: number, colors: ThemeColors) {
  if (paintedStripes?.count === count && paintedStripes.colors === colors) {
    return paintedStripes.layers;
  }

  const spans = Array.from({ length: Math.ceil(count / 2) }, (_, i) => ({
    from: -Infinity,
    to: Infinity,
    top: 2 * i * ROW_PX,
    height: ROW_PX,
  }));

  const layers = [{ paint: { color: colors.foreground, opacity: STRIPE_OPACITY }, spans }];
  paintedStripes = { count, colors, layers };

  return layers;
}

/**
 * The bars of every row, all in one canvas behind the names. The canvas moves with the list on the UI
 * thread, so a scroll never waits for a row to draw. Only a row that changed draws again.
 */
function RowSpans({
  rows,
  selectedId,
  scrollY,
}: {
  rows: readonly ShownRow[];
  selectedId: string | null;
  scrollY: SharedValue<number>;
}) {
  const colors = useThemeColors();

  const spanRows = [
    { key: "stripes", top: 0, layers: stripePaint(rows.length, colors) },
    ...rows.map((row, index) => ({
      key: row.key,
      top: index * ROW_PX,
      layers: rowPaint(row.lane, pickedSpans(row, selectedId), colors),
    })),
  ];

  return (
    <View pointerEvents="none" testID="history-row-spans" style={StyleSheet.absoluteFill}>
      <TimeTrackSpans layers={NO_LAYERS} rows={spanRows} scrollY={scrollY} />
    </View>
  );
}

const rowName = (row: ShownRow) =>
  row.kind === "taxonomy" ? formatTaxonomyKey(row.lane.taxonomy) : row.lane.label;

const rowItemId = (key: string) => `history-row-item-${key}`;

const HistoryRow = memo(function HistoryRow({
  row,
  selected,
  keyCursor,
  labelWidth,
}: {
  row: ShownRow;
  selected: boolean;
  keyCursor: boolean;
  labelWidth: number;
}) {
  const colors = useThemeColors();
  const name = rowName(row);

  const onMap = useEntityStore(
    (s) => row.kind !== "taxonomy" && s.entities.get(row.lane.id)?.geo !== undefined,
  );

  return (
    <View
      style={{ height: ROW_PX }}
      testID={`history-row-${row.key}`}
      nativeID={rowItemId(row.key)}
      role="treeitem"
      aria-label={name}
      aria-level={row.kind === "taxonomy" ? 2 : 1}
      aria-selected={selected}
      aria-expanded={row.kind === "detector" ? row.open : undefined}
      className={cn(keyCursor && "web:ring-1 web:ring-inset web:ring-foreground/60")}
    >
      <LinearGradient
        pointerEvents="none"
        colors={[colors.background, ...fadeColors(colors.background)]}
        locations={LABEL_FADE_LOCATIONS}
        {...ACROSS}
        className={cn(
          "absolute top-0 bottom-0 left-0 flex-row items-center gap-1.5 pr-6",
          row.kind === "taxonomy" ? "pl-8" : "pl-3",
        )}
        style={{ width: labelWidth }}
      >
        {row.kind === "detector" && (
          <View className={cn(row.open && "rotate-90")}>
            <ChevronRight size={14} strokeWidth={2} color={colors.controlFg} aria-hidden />
          </View>
        )}
        <Text
          numberOfLines={1}
          aria-current={selected || undefined}
          className={cn(
            "text-13 min-w-0 flex-1",
            NAME_COLOR[selected ? "selected" : onMap ? "onMap" : "offMap"],
          )}
        >
          {name}
        </Text>
      </LinearGradient>
    </View>
  );
});

const MOVES = new Set(["ArrowDown", "ArrowUp", "Home", "End"]);

const focusFromKeys = () =>
  Platform.OS === "web" && document.activeElement?.matches(":focus-visible") === true;

export function rowLabelWidth(trackWidth: number) {
  return Math.round(Math.min(240, Math.max(96, trackWidth * 0.16)));
}

export type RowCursor = { key: string | null; lastIndex: number };

export function HistoryRows({
  rows,
  selectedId,
  labelWidth,
  scrollY,
  cursor,
  onCursor,
  onActivate,
}: {
  rows: readonly ShownRow[];
  selectedId: string | null;
  labelWidth: number;
  /** the list's scroll offset, kept on the UI thread */
  scrollY: SharedValue<number>;
  cursor: RowCursor;
  onCursor: (cursor: RowCursor) => void;
  onActivate: (row: ShownRow) => void;
}) {
  const list = useAnimatedRef<FlatList<ShownRow>>();
  const scroll = useTimeTrackScroll();
  const [focus, setFocus] = useState<"none" | "pointer" | "keys">("none");

  const found = rows.findIndex((row) => row.key === cursor.key);
  const at = found === -1 ? Math.min(cursor.lastIndex, rows.length - 1) : found;

  useScrollOffset(list, scrollY);

  const keys = useRef<View>(null);
  const latest = useRef({ rows, at, onCursor, onActivate, focus });
  latest.current = { rows, at, onCursor, onActivate, focus };

  // The gesture library turns Enter and Space on a view inside the track into a press on it, so the
  // rows take their keys here and stop them. A React key handler would run after the library's.
  useEffect(() => {
    const el = keys.current;

    if (Platform.OS !== "web" || !(el instanceof HTMLElement)) return;

    const onKeyDown = (event: KeyboardEvent) => {
      const {
        rows: shown,
        at: index,
        onCursor: move,
        onActivate: activate,
        focus: by,
      } = latest.current;
      const row = shown[index];

      if (!MOVES.has(event.key) && !(event.key === "Enter" && row)) return;

      event.preventDefault();
      event.stopPropagation();

      if (by !== "keys") setFocus("keys");

      const moveTo = (to: number) => {
        const next = Math.max(0, Math.min(shown.length - 1, to));

        move({ key: shown[next]?.key ?? null, lastIndex: next });

        if (shown.length > 0) list.current?.scrollToIndex({ index: next, viewPosition: 0.5 });
      };

      if (event.key === "ArrowDown") moveTo(index + 1);
      else if (event.key === "ArrowUp") moveTo(index - 1);
      else if (event.key === "Home") moveTo(0);
      else if (event.key === "End") moveTo(shown.length - 1);
      else if (row) activate(row);
    };

    const onPointerDown = () => setFocus((now) => (now === "none" ? now : "pointer"));

    el.addEventListener("keydown", onKeyDown);
    el.addEventListener("pointerdown", onPointerDown);

    return () => {
      el.removeEventListener("keydown", onKeyDown);
      el.removeEventListener("pointerdown", onPointerDown);
    };
  }, [list]);

  const renderRow = useCallback(
    ({ item, index }: ListRenderItemInfo<ShownRow>) => (
      <HistoryRow
        row={item}
        selected={pickedSpans(item, selectedId) !== null}
        keyCursor={focus === "keys" && index === at}
        labelWidth={labelWidth}
      />
    ),
    [selectedId, labelWidth, focus, at],
  );

  const flatList = (
    <FlatList
      ref={list}
      testID="history-rows"
      // Rows reorder between answers. The browser's scroll anchoring would follow a moved row and
      // scroll the list to where that row went.
      className="web:[overflow-anchor:none] outline-none"
      role="tree"
      aria-label="Timeline rows"
      aria-activedescendant={focus !== "none" && rows[at] ? rowItemId(rows[at].key) : undefined}
      onFocus={() => setFocus(focusFromKeys() ? "keys" : "pointer")}
      onBlur={() => setFocus("none")}
      data={rows}
      extraData={`${selectedId} ${labelWidth} ${focus} ${at}`}
      keyExtractor={(row) => row.key}
      getItemLayout={(_, index) => ({ length: ROW_PX, offset: ROW_PX * index, index })}
      renderItem={renderRow}
      tabIndex={0}
      initialNumToRender={30}
      scrollEventThrottle={16}
      scrollEnabled={scroll.scrollEnabled}
      contentContainerStyle={{ paddingBottom: LIST_END_PX }}
    />
  );

  return (
    <View ref={keys} className="flex-1">
      <RowSpans rows={rows} selectedId={selectedId} scrollY={scrollY} />
      <ScrollShadow visibility="end" size="lg" surface="background" className="flex-1">
        {scroll.gesture ? (
          <GestureDetector gesture={scroll.gesture}>{flatList}</GestureDetector>
        ) : (
          flatList
        )}
      </ScrollShadow>
    </View>
  );
}
