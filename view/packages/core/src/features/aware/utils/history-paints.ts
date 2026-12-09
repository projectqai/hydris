import type { ThemeColors } from "@hydris/ui/lib/theme";
import type { TimeTrackPaint } from "@hydris/ui/time-track";

import type { TrackStatus } from "../../../lib/api/use-track-utils";
import type { TimelineGlyph, TimelineLayer, TimelineMark, TimelinePaint } from "./history-scene";

type ColorToken = {
  [K in keyof ThemeColors]: ThemeColors[K] extends string ? K : never;
}[keyof ThemeColors];

type Paint = Omit<TimeTrackPaint, "color"> & { color: ColorToken };

const PAINTS: Record<TimelineMark, Paint> = {
  // where nothing was recorded, so it does not read as a time when nothing happened
  unrecorded: { color: "mutedForeground", opacity: 0.65, stroke: 1, hatch: 6 },
  quiet: { color: "mutedForeground", opacity: 0.3 },
  lateChanges: { color: "violetForeground" },
  picked: { color: "timelineAccent", stroke: 1 },
  late: { color: "violetForeground" },
  alert: { color: "redForeground" },
  sensor: { color: "pendingForeground" },
  trackLost: { color: "controlFg", opacity: 0.35 },
  track: { color: "controlFg", stroke: 1.5 },
};

// a faded fill alone is too faint against the row, so its outline is in the row's full colour
const ROW_LOOKS: Record<"current" | "alive" | "outline", Omit<TimeTrackPaint, "color">> = {
  current: {},
  alive: { opacity: 0.3 },
  outline: { stroke: 1 },
};

// an entity without an identity draws grey, as the lanes did before the engine sent one
export const ROW_COLORS: Record<TrackStatus, ColorToken> = {
  Blue: "timelineFriend",
  Red: "timelineHostile",
  Neutral: "timelineNeutral",
  Unknown: "timelineUnknown",
  Unclassified: "mutedForeground",
};

function markPaint(mark: TimelineMark, colors: ThemeColors): TimeTrackPaint {
  const { color, ...rest } = PAINTS[mark];

  return { color: colors[color], ...rest };
}

function paintOf(paint: TimelinePaint, colors: ThemeColors): TimeTrackPaint {
  if ("mark" in paint) return markPaint(paint.mark, colors);

  if ("affiliation" in paint) {
    return { color: colors[ROW_COLORS[paint.affiliation]], opacity: paint.opacity };
  }

  return { color: colors[ROW_COLORS[paint.row]], ...ROW_LOOKS[paint.look] };
}

export function paintedLayers(layers: readonly TimelineLayer[], colors: ThemeColors) {
  return layers.map((layer) => ({ ...layer, paint: paintOf(layer.paint, colors) }));
}

const AFFILIATED_MARKS: ReadonlySet<TimelineMark> = new Set(["track", "trackLost"]);

function glyphPaint(mark: TimelineMark, affiliation: TrackStatus | undefined, colors: ThemeColors) {
  const paint = markPaint(mark, colors);

  if (!affiliation || affiliation === "Unclassified" || !AFFILIATED_MARKS.has(mark)) return paint;

  return { ...paint, color: colors[ROW_COLORS[affiliation]] };
}

export function paintedGlyphs(glyphs: readonly TimelineGlyph[], colors: ThemeColors) {
  return glyphs.map(({ affiliation, ...glyph }) => ({
    ...glyph,
    paints: glyph.paints.map((mark) => glyphPaint(mark, affiliation, colors)),
  }));
}
