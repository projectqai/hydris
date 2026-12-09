import type { TimeWindow } from "@hydris/ui/lib/time-window";
import type { TimeTrackGlyphFigure, TimeTrackSpan } from "@hydris/ui/time-track";
import { HistoryEventKind } from "@projectqai/proto/history";

import { identityStatus, type TrackStatus } from "../../../lib/api/use-track-utils";
import type { HistoryBar, HistoryMarker } from "../store/history-store";
import type {
  DetectorLane,
  Interval,
  Lane,
  LaneEntity,
  LaneRow,
  LanesCapped,
  TaxonomyLane,
  TaxonomyPick,
} from "./history-lanes";

export type TimelineMark =
  | "unrecorded"
  | "quiet"
  | "lateChanges"
  | "picked"
  | "late"
  | "alert"
  | "sensor"
  | "trackLost"
  | "track";

type Affiliated = Exclude<TrackStatus, "Unclassified">;

export type TimelinePaint =
  | { mark: TimelineMark }
  | { row: TrackStatus; look: "current" | "alive" | "outline" }
  | { affiliation: Affiliated; opacity?: number };

export type TimelineLayer = {
  paint: TimelinePaint;
  spans: TimeTrackSpan[];
  minWidthPx?: number;
  gapPx?: number;
};

export type TimelineGlyph = {
  at: number;
  figure: TimeTrackGlyphFigure;
  rank: number;
  paints: TimelineMark[];
  affiliation?: TrackStatus;
};

type TimelineData = {
  window: TimeWindow;
  /** the first recorded instant; null until the recorder answers */
  recordedFrom: number | null;
  bars: readonly HistoryBar[];
  markers: readonly HistoryMarker[];
};

export type TimelineTarget = { kind: "live" } | { kind: "instant"; at: number };

export type TimelinePress = {
  target: TimelineTarget | null;
  rowId: string | null;
  rowKey: string | null;
  toggleDetectorId: string | null;
  pick: TaxonomyPick | null;
};

export type ShownRow =
  | { kind: "entity"; key: string; lane: LaneEntity }
  | { kind: "detector"; key: string; lane: DetectorLane; open: boolean }
  | { kind: "taxonomy"; key: string; lane: TaxonomyLane; detectorId: string };

export function shownRows(rows: readonly LaneRow[], open: readonly string[]): ShownRow[] {
  return rows.flatMap((row): ShownRow[] => {
    if (row.kind === "entity") return [{ kind: "entity", key: `entity:${row.id}`, lane: row }];

    const opened = open.includes(row.id);
    const key = `detector:${row.id}`;
    const detector: ShownRow = { kind: "detector", key, lane: row, open: opened };

    if (!opened) return [detector];

    return [
      detector,
      ...row.taxonomies.map(
        (lane): ShownRow => ({
          kind: "taxonomy",
          key: `taxonomy:${row.id}/${lane.taxonomy}`,
          lane,
          detectorId: row.id,
        }),
      ),
    ];
  });
}

export function pickedSpans(row: ShownRow, selectedId: string | null): readonly Interval[] | null {
  if (selectedId === null) return null;

  const ofEntity = (entities: LaneEntity[]) =>
    entities.find((entity) => entity.id === selectedId)?.alive ?? null;

  if (row.kind === "taxonomy") return ofEntity(row.lane.entities);

  if (row.lane.id === selectedId) return row.lane.alive;

  if (row.kind === "entity" || row.open) return null;

  for (const taxonomy of row.lane.taxonomies) {
    const alive = ofEntity(taxonomy.entities);

    if (alive) return alive;
  }

  return null;
}

export const ROW_PX = 24;
const ROW_SPAN_PX = 12;
const ROW_SPAN_TOP = (ROW_PX - ROW_SPAN_PX) / 2;

// a span is never narrower than this, so a short sighting still shows
const ROW_SPAN_MIN_PX = 4;

// how far (px) a press may miss a row's span and still select it
const HIT_SLOP_PX = 8;

/** how stale the timeline's right edge may be and still count as now */
const POLL_SLACK_MS = 10_000;

// the right edge is live this close to it, px
const LIVE_EDGE_PX = 2;

const MARKER_GLYPHS: Record<HistoryEventKind, Omit<TimelineGlyph, "at"> | null> = {
  [HistoryEventKind.HistoryEventKindInvalid]: null,
  [HistoryEventKind.HistoryEventKindLate]: { figure: "diamond", rank: 1, paints: ["late"] },
  [HistoryEventKind.HistoryEventKindTrackNew]: { figure: "circle", rank: 2, paints: ["track"] },
  // a lost track is a filled ring
  [HistoryEventKind.HistoryEventKindTrackLost]: {
    figure: "circle",
    rank: 2,
    paints: ["trackLost", "track"],
  },
  [HistoryEventKind.HistoryEventKindSensor]: { figure: "square", rank: 3, paints: ["sensor"] },
  [HistoryEventKind.HistoryEventKindAlert]: { figure: "triangle", rank: 4, paints: ["alert"] },
};

type Stacked = Exclude<Affiliated, "Blue">;

// bottom to top, so hostile is on top where it is seen first
const STACK_ORDER: readonly Stacked[] = ["Neutral", "Unknown", "Red"];

const SEVERITY: readonly Affiliated[] = ["Red", "Unknown", "Neutral", "Blue"];

function severityTiebreak(affiliation: TrackStatus) {
  const i = SEVERITY.findIndex((status) => status === affiliation);

  if (i === -1) return 0;

  return (SEVERITY.length - i) / (SEVERITY.length + 1);
}

export function markerGlyphs(markers: readonly HistoryMarker[]): TimelineGlyph[] {
  return markers.flatMap((marker) => {
    const glyph = MARKER_GLYPHS[marker.kind];

    if (!glyph) return [];

    if (!marker.affiliation) return [{ at: marker.t, ...glyph }];

    const rank = glyph.rank + severityTiebreak(marker.affiliation);

    return [{ at: marker.t, ...glyph, rank, affiliation: marker.affiliation }];
  });
}

// under a stack's first part, so a single change still shows
const STACK_MIN_PX = 4;
const QUIET_PX = 2;

// unknown is most of a stack, so it is quieter and the rest stands out
const UNKNOWN_OPACITY = 0.55;

const HEAT_MIN = 0.35;

const affiliated = (bar: HistoryBar) =>
  STACK_ORDER.reduce((n, status) => n + (bar.affiliations[status] ?? 0), 0);

const onlyFriendly = (bar: HistoryBar) => affiliated(bar) === 0 && (bar.affiliations.Blue ?? 0) > 0;

function barLayers(bars: readonly HistoryBar[], bucketMs: number, height: number): TimelineLayer[] {
  const perChange = (height - STACK_MIN_PX) / Math.max(1, ...bars.map(affiliated));

  const stacks: Record<Stacked, TimeTrackSpan[]> = {
    Neutral: [],
    Unknown: [],
    Red: [],
  };

  const quiet: TimeTrackSpan[] = [];
  const late: TimeTrackSpan[] = [];

  for (const bar of bars) {
    if (onlyFriendly(bar)) continue;

    const span = { from: bar.t, to: bar.t + bucketMs };
    const lateShare = bar.changes > 0 ? Math.min(bar.late, bar.changes) / bar.changes : 0;

    if (affiliated(bar) === 0) {
      if (bar.changes === 0) continue;

      const top = height - QUIET_PX;
      quiet.push({ ...span, top, height: QUIET_PX });

      if (lateShare > 0) late.push({ ...span, top, height: lateShare * QUIET_PX });

      continue;
    }

    let top = height;
    let floor = STACK_MIN_PX;

    for (const status of STACK_ORDER) {
      const n = bar.affiliations[status] ?? 0;

      if (n === 0) continue;

      const tall = n * perChange + floor;

      floor = 0;
      top -= tall;
      stacks[status].push({ ...span, top, height: tall });
    }

    if (lateShare > 0) late.push({ ...span, top, height: lateShare * (height - top) });
  }

  return [
    { paint: { mark: "quiet" }, spans: quiet, gapPx: 1, minWidthPx: 1 },
    ...STACK_ORDER.map((status) => ({
      paint:
        status === "Unknown"
          ? { affiliation: status, opacity: UNKNOWN_OPACITY }
          : { affiliation: status },
      spans: stacks[status],
      gapPx: 1,
      minWidthPx: 1,
    })),
    { paint: { mark: "lateChanges" }, spans: late, gapPx: 1, minWidthPx: 1 },
  ];
}

/** One block a bucket, in the most severe affiliation counted in it, the busier the more opaque. */
export function stripBlocks(
  bars: readonly HistoryBar[],
  bucketMs: number,
  height: number,
): TimelineLayer[] {
  const most = Math.max(1, ...bars.map(affiliated));

  return bars.flatMap((bar): TimelineLayer[] => {
    if (onlyFriendly(bar) || (bar.changes === 0 && affiliated(bar) === 0)) return [];

    const spans = [{ from: bar.t, to: bar.t + bucketMs, top: 0, height }];
    const status = SEVERITY.find((s) => (bar.affiliations[s] ?? 0) > 0);

    if (!status) return [{ paint: { mark: "quiet" }, spans, gapPx: 1, minWidthPx: 1 }];

    const opacity = HEAT_MIN + (1 - HEAT_MIN) * (affiliated(bar) / most);

    return [{ paint: { affiliation: status, opacity }, spans, gapPx: 1, minWidthPx: 1 }];
  });
}

export function unrecordedLayers(
  { window, recordedFrom }: Pick<TimelineData, "window" | "recordedFrom">,
  height: number,
): TimelineLayer[] {
  if (recordedFrom === null) return [];

  // from far enough back that a pan or a zoom out does not reveal its start
  const from = recordedFrom - 2 * (window.to - window.from);

  return [{ paint: { mark: "unrecorded" }, spans: [{ from, to: recordedFrom, top: 0, height }] }];
}

/** Spans are in time. Only their heights are in px. */
export function histogramContent(data: TimelineData, bucketMs: number, height: number) {
  return {
    layers: [...unrecordedLayers(data, height), ...barLayers(data.bars, bucketMs, height)],
    glyphs: markerGlyphs(data.markers),
  };
}

/** A row's layers, in px of the row. Where it was alive draws under where it was current. */
export function rowLayers(lane: Lane, picked: readonly Interval[] | null): TimelineLayer[] {
  const row = identityStatus(lane.identity);

  const box = ([from, to]: Interval) => ({ from, to, top: ROW_SPAN_TOP, height: ROW_SPAN_PX });

  const alive = lane.alive.map(box);
  const minWidthPx = ROW_SPAN_MIN_PX;

  const layers: TimelineLayer[] = [
    { paint: { row, look: "alive" }, spans: alive, minWidthPx },
    { paint: { row, look: "outline" }, spans: alive, minWidthPx },
    { paint: { row, look: "current" }, spans: lane.current.map(box), minWidthPx },
  ];

  if (picked) layers.push({ paint: { mark: "picked" }, spans: picked.map(box), minWidthPx });

  return layers;
}

/** The right edge is live only while the timeline ends now. */
export function instantTarget(
  window: TimeWindow,
  msPerPx: number,
  at: number,
  now: number,
): TimelineTarget {
  if (at >= window.to - LIVE_EDGE_PX * msPerPx && now - window.to < POLL_SLACK_MS) {
    return { kind: "live" };
  }

  return { kind: "instant", at };
}

export function nameAction(row: ShownRow | undefined): TimelinePress {
  return {
    target: null,
    rowId: row && row.kind !== "taxonomy" ? row.lane.id : null,
    rowKey: row?.key ?? null,
    toggleDetectorId: row?.kind === "detector" ? row.lane.id : null,
    pick: null,
  };
}

const pressOnLabel = (rows: readonly ShownRow[], yFromFirstRow: number) =>
  nameAction(rows[Math.floor(yFromFirstRow / ROW_PX)]);

export function pressTarget(
  window: TimeWindow,
  rows: readonly ShownRow[],
  press: { at: number; x: number; y: number; msPerPx: number; now: number },
  labelWidth: number,
  scrolled: number,
): TimelinePress {
  const { at, x, msPerPx, now } = press;
  const onAxisOrMarkers = press.y < 0;

  if (onAxisOrMarkers) {
    const target = x < labelWidth ? null : instantTarget(window, msPerPx, at, now);

    return { target, rowId: null, rowKey: null, toggleDetectorId: null, pick: null };
  }

  const y = press.y + scrolled;

  if (x < labelWidth) return pressOnLabel(rows, y);

  let best: { row: ShownRow; distance: number } | null = null;

  for (const [i, row] of rows.entries()) {
    const top = i * ROW_PX + ROW_SPAN_TOP;
    const bottom = top + ROW_SPAN_PX;
    const dy = y < top ? top - y : y > bottom ? y - bottom : 0;

    if (dy > HIT_SLOP_PX) continue;

    for (const [start, end] of row.lane.alive) {
      const dx = (at < start ? start - at : at > end ? at - end : 0) / msPerPx;
      const distance = Math.hypot(dx, dy);

      if (distance <= HIT_SLOP_PX && (!best || distance < best.distance)) {
        best = { row, distance };
      }
    }
  }

  if (!best) {
    return {
      target: instantTarget(window, msPerPx, at, now),
      rowId: null,
      rowKey: null,
      toggleDetectorId: null,
      pick: null,
    };
  }

  const { row } = best;
  const into = Math.min(Math.max(at, row.lane.alive[0]![0]), row.lane.alive.at(-1)![1]);

  return {
    target: instantTarget(window, msPerPx, into, now),
    rowId: row.kind === "taxonomy" ? null : row.lane.id,
    rowKey: row.key,
    toggleDetectorId: null,
    pick:
      row.kind === "taxonomy"
        ? { detectorId: row.detectorId, taxonomy: row.lane.taxonomy, at: into }
        : null,
  };
}

const aliveIn = (window: TimeWindow, { alive }: Lane) =>
  alive.some(([start, end]) => end > window.from && start < window.to);

type TimelineView = {
  recorded: boolean | null;
  drawn: boolean | null;
  incomplete: LanesCapped | null;
};

const COUNT = new Intl.NumberFormat("en-US");

export function timelineMessage(
  view: TimelineView,
  history: {
    available: boolean | null;
    error: string | null;
    paused: boolean;
    lanesError: string | null;
    snapshotCapped: boolean;
  },
): string | null {
  if (history.available === false || history.error) return "History unavailable";

  if (history.lanesError) return `Could not load lanes: ${history.lanesError}`;

  if (history.snapshotCapped) return "Map incomplete";

  if (view.incomplete) {
    const { sent, total } = view.incomplete;

    return `Showing ${COUNT.format(sent)} of ${COUNT.format(total)}`;
  }

  if (history.paused && view.drawn !== true) return "Recording stopped";

  if (view.drawn !== false) return null;

  if (view.recorded === false) return "No data";

  if (view.recorded) return "No detections or tracks";

  return null;
}

type Read = TimeWindow & { follows?: boolean };

const READ_CLOCK_SKEW_SHARE = 1 / 500;

function covers(read: Read | null, window: Read) {
  if (!read) return false;

  const slack = (window.to - window.from) * READ_CLOCK_SKEW_SHARE;

  // Both are the span up to now, so an answer committed a poll before the screen moves still
  // covers it.
  if (read.follows && window.follows) {
    return read.to - read.from >= window.to - window.from - slack;
  }

  return (
    read.from <= window.from + slack && (read.follows === true || read.to >= window.to - slack)
  );
}

export function windowView(
  window: Read,
  answers: {
    bars: readonly HistoryBar[];
    bucketMs: number;
    barsFor: Read | null;
    rows: readonly Lane[] | null;
    lanesFor: Read | null;
    capped: LanesCapped | null;
  },
): TimelineView & { rowsKnown: boolean } {
  const { bars, bucketMs, barsFor, rows, lanesFor, capped } = answers;
  const rowsKnown = rows !== null && covers(lanesFor, window);

  const recorded = covers(barsFor, window)
    ? bars.some((bar) => bar.changes > 0 && bar.t < window.to && bar.t + bucketMs > window.from)
    : null;

  const drawn = rows?.some((row) => aliveIn(window, row)) ? true : rowsKnown ? false : null;

  return { recorded, drawn, incomplete: capped, rowsKnown };
}

const LEGEND_ORDER: readonly TrackStatus[] = ["Red", "Unknown", "Neutral", "Blue", "Unclassified"];

export const AFFILIATION_LABELS: Record<TrackStatus, string> = {
  Red: "Hostile",
  Unknown: "Unknown",
  Neutral: "Neutral",
  Blue: "Friend",
  Unclassified: "Unclassified",
};

export function legendKey(window: TimeWindow, rows: readonly Lane[]) {
  const drawn = new Set<TrackStatus>();

  for (const row of rows) {
    if (aliveIn(window, row)) drawn.add(identityStatus(row.identity));
  }

  return LEGEND_ORDER.filter((status) => drawn.has(status));
}
