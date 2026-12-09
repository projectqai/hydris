import { msPerPx, pxAt, snapPx, type TimeWindow } from "../lib/time-window";

/** Filled, outlined `stroke` px wide, or hatched at 45° with lines `hatch` px apart. */
export type TimeTrackPaint = { color: string; opacity?: number; stroke?: number; hatch?: number };

/** A line `paint.stroke` px wide through instants at `y` px within the content. */
export type TimeTrackLine = {
  paint: TimeTrackPaint;
  points: readonly { at: number; y: number }[];
};

/** `from` and `to` are instants, `top` and `height` px within the content. */
export type TimeTrackSpan = { from: number; to: number; top: number; height: number };

/** A span draws at least `minWidthPx` wide, and `gapPx` short of its end. */
export type TimeTrackLayer = {
  paint: TimeTrackPaint;
  spans: readonly TimeTrackSpan[];
  minWidthPx?: number;
  gapPx?: number;
};

/**
 * One row of a list. `top` is px from the list's top, and its spans' tops are px within the row. The
 * row keeps its drawing while `layers` is the same array.
 */
export type TimeTrackSpanRow = { key: string; top: number; layers: readonly TimeTrackLayer[] };

export type TimeTrackGlyphFigure = "triangle" | "square" | "diamond" | "circle";

/** Where glyphs crowd, the one with the highest rank draws. */
export type TimeTrackGlyph = {
  at: number;
  figure: TimeTrackGlyphFigure;
  rank: number;
  paints: readonly TimeTrackPaint[];
};

export type Box = { x: number; y: number; width: number; height: number };

// glyphs closer than this share a column
const GLYPH_COLUMN_PX = 12;
const GLYPH_TOP_PX = 2;

const GLYPH_SIZE: Record<TimeTrackGlyphFigure, { width: number; height: number }> = {
  triangle: { width: 10, height: 9 },
  square: { width: 8, height: 8 },
  diamond: { width: 10, height: 10 },
  circle: { width: 8, height: 8 },
};

export function spanBox(
  span: TimeTrackSpan,
  layer: TimeTrackLayer,
  window: TimeWindow,
  width: number,
  pixelRatio: number,
): Box | null {
  "worklet";

  // kept a px beyond the edges, so a span reaching far outside does not draw at extreme coordinates
  const left = Math.max(-1, snapPx(pxAt(window, width, span.from), pixelRatio));
  const right = Math.min(width + 1, snapPx(pxAt(window, width, span.to), pixelRatio));

  if (right < 0 || left > width) return null;

  const top = snapPx(span.top, pixelRatio);

  return {
    x: left,
    y: top,
    width: Math.max(layer.minWidthPx ?? 0, right - left - (layer.gapPx ?? 0)),
    height: snapPx(span.top + span.height, pixelRatio) - top,
  };
}

export function linePoints(line: TimeTrackLine, window: TimeWindow, width: number) {
  "worklet";

  return line.points.map((point) => ({ x: pxAt(window, width, point.at), y: point.y }));
}

/**
 * The hatch lines crossing a box, rising to the right. They sit on a fixed grid of the canvas, so
 * boxes side by side hatch as one.
 */
export function hatchLines(box: Box, spacing: number) {
  "worklet";

  const lines: { x1: number; y1: number; x2: number; y2: number }[] = [];
  const bottom = box.y + box.height;
  const first = Math.floor((box.x - box.height) / spacing) * spacing;

  for (let x = first; x < box.x + box.width; x += spacing) {
    lines.push({ x1: x, y1: bottom, x2: x + box.height, y2: box.y });
  }

  return lines;
}

function glyphBox(figure: TimeTrackGlyphFigure, x: number): Box {
  "worklet";

  const { width, height } = GLYPH_SIZE[figure];

  return { x: x - width / 2, y: GLYPH_TOP_PX, width, height };
}

/**
 * One glyph per column of time a glyph wide. Columns are fixed in time, so the glyph a column shows
 * does not change while it pans.
 */
export function shownGlyphs(
  glyphs: readonly TimeTrackGlyph[],
  window: TimeWindow,
  width: number,
  pixelRatio: number,
) {
  "worklet";

  const column = GLYPH_COLUMN_PX * msPerPx(window, width);
  const byColumn = new Map<number, TimeTrackGlyph>();

  for (const glyph of glyphs) {
    if (glyph.at < window.from || glyph.at > window.to) continue;

    const key = Math.floor(glyph.at / column);
    const shown = byColumn.get(key);

    if (!shown || glyph.rank > shown.rank) byColumn.set(key, glyph);
  }

  return [...byColumn.values()].map((glyph) => ({
    glyph,
    box: glyphBox(glyph.figure, snapPx(pxAt(window, width, glyph.at), pixelRatio)),
  }));
}

// Scales from the left edge, then translates in px. The drawing is `paintedWidth` px wide.
export function contentTransform(
  painted: TimeWindow,
  shown: TimeWindow,
  width: number,
  paintedWidth: number,
) {
  "worklet";

  return {
    scale:
      ((painted.to - painted.from) / Math.max(1, shown.to - shown.from)) *
      (width / Math.max(1, paintedWidth)),
    translate: pxAt(shown, width, painted.from),
  };
}
