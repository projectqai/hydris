/** A span of time in whole milliseconds since the epoch. */
export type TimeWindow = { from: number; to: number };

export type TimeWindowLimits = {
  /** the narrowest window a zoom stops at */
  minSpan: number;
  /** what the window may show, such as the recording up to now */
  bounds: TimeWindow;
};

const LINE_PX = 16;
const PAGE_PX = 400;
const MAX_WHEEL_ZOOM = 2;

// the values of WheelEvent.DOM_DELTA_LINE and DOM_DELTA_PAGE. A phone has no WheelEvent to read them from.
const WHEEL_DELTA_MODE = { line: 1, page: 2 } as const;

// a trackpad pinch arrives as small wheel deltas, so one px zooms by about 1 %
const ZOOM_PER_PX = 0.01;

export function pxAt(window: TimeWindow, width: number, at: number): number {
  "worklet";

  return ((at - window.from) / Math.max(1, window.to - window.from)) * width;
}

export function msPerPx(window: TimeWindow, width: number): number {
  "worklet";

  return (window.to - window.from) / Math.max(1, width);
}

/**
 * The window a track shows when `window` fills it right of its first `insetPx`, such as the part
 * names drawn over its start cover. What is under them is before `window`.
 */
export function insetWindow(window: TimeWindow, width: number, insetPx: number): TimeWindow {
  "worklet";

  if (!(insetPx > 0)) return window;

  return { from: window.from - insetPx * msPerPx(window, width - insetPx), to: window.to };
}

/** The part of a shown window right of its first `insetPx`: what `insetWindow` was given. */
export function clearWindow(shown: TimeWindow, width: number, insetPx: number): TimeWindow {
  "worklet";

  if (!(insetPx > 0)) return shown;

  return { from: shown.from + insetPx * msPerPx(shown, width), to: shown.to };
}

// Half a window past each edge, so a pan or a zoom out until the next settle shows drawing that is
// already there.
const DRAWN_BEYOND = 0.5;

export function drawnWindow(window: TimeWindow): TimeWindow {
  "worklet";

  const beyond = (window.to - window.from) * DRAWN_BEYOND;

  return { from: window.from - beyond, to: window.to + beyond };
}

/** The drawing of `drawn` shows `window` at its scale, with a quarter window left past each edge. */
export function drawnCovers(drawn: TimeWindow, window: TimeWindow): boolean {
  const span = window.to - window.from;
  const left = span * (DRAWN_BEYOND / 2);
  const sameSpan = Math.abs(drawn.to - drawn.from - span * (1 + 2 * DRAWN_BEYOND)) < 1;

  return sameSpan && window.from - left >= drawn.from && window.to + left <= drawn.to;
}

/**
 * Keeps the drawn window while `window` only moved and a quarter window of drawing is left past each
 * edge. A clock that follows now then draws again every quarter window, not at every step. A zoom
 * draws again at once.
 */
export function keptDrawnWindow(drawn: TimeWindow, window: TimeWindow): TimeWindow {
  return drawnCovers(drawn, window) ? drawn : drawnWindow(window);
}

export function drawnWidth(width: number) {
  return width * (1 + 2 * DRAWN_BEYOND);
}

/** Rounds to the nearest whole device pixel, so edges and lines stay sharp. */
export function snapPx(px: number, pixelRatio: number): number {
  "worklet";

  return Math.round(px * pixelRatio) / pixelRatio;
}

/** The instant a px offset on a track that shows the window points at, kept within the window. */
export function instantAtPx(window: TimeWindow, width: number, px: number): number {
  "worklet";

  if (!(width > 0)) return window.to;

  return window.from + (Math.min(width, Math.max(0, px)) / width) * (window.to - window.from);
}

function fit(from: number, span: number, bounds: TimeWindow, previous: TimeWindow): TimeWindow {
  "worklet";

  const start = Math.max(bounds.from, Math.min(from, bounds.to - span));
  const end = Math.min(bounds.to, start + span);

  if (start === previous.from && end === previous.to) return previous;

  return { from: start, to: end };
}

/**
 * Zooms by `factor` (below 1 zooms in) so that the instant `anchor` stays where it is on screen,
 * within the limits.
 */
export function zoomWindow(
  window: TimeWindow,
  anchor: number,
  factor: number,
  { minSpan, bounds }: TimeWindowLimits,
): TimeWindow {
  "worklet";

  const span = window.to - window.from;

  if (!(span > 0) || !Number.isFinite(factor) || factor <= 0) return window;

  const at = Math.min(Math.max(Math.round(anchor), window.from), window.to);
  const next = Math.max(minSpan, Math.round(span * factor));
  const from = at - Math.round(((at - window.from) * next) / span);

  return fit(from, next, bounds, window);
}

/** Moves the window by `deltaMs` without leaving the bounds or changing its span. */
export function panWindow(window: TimeWindow, deltaMs: number, bounds: TimeWindow): TimeWindow {
  "worklet";

  const span = window.to - window.from;

  return fit(window.from + Math.round(deltaMs), span, bounds, window);
}

/**
 * A wheel delta in px, `deltaMode` as the browser gives it: px, lines or pages. Keep it above its
 * callers. The worklet transform turns it into a constant, which is not hoisted.
 */
export function wheelDeltaPx(delta: number, deltaMode: number): number {
  "worklet";

  if (deltaMode === WHEEL_DELTA_MODE.line) return delta * LINE_PX;

  if (deltaMode === WHEEL_DELTA_MODE.page) return delta * PAGE_PX;

  return delta;
}

/**
 * The zoom factor of one wheel event, `deltaMode` as the browser gives it: scrolling down zooms
 * out.
 */
export function wheelZoomFactor(deltaY: number, deltaMode: number): number {
  "worklet";

  const px = wheelDeltaPx(deltaY, deltaMode);

  return Math.min(MAX_WHEEL_ZOOM, Math.max(1 / MAX_WHEEL_ZOOM, Math.exp(px * ZOOM_PER_PX)));
}

/**
 * A finger pinch as it began. `focalX` and `left`, the track's left edge, are in the coordinates
 * the gesture reports.
 */
export type PinchStart = { window: TimeWindow; focalX: number; left: number; width: number };

/**
 * The window a finger pinch shows at `scale` with its focal point at `focalX`: the instant under the
 * fingers when it began stays under them.
 */
export function pinchWindow(
  start: PinchStart,
  scale: number,
  focalX: number,
  limits: TimeWindowLimits,
): TimeWindow {
  "worklet";

  const at = instantAtPx(start.window, start.width, start.focalX - start.left);
  const zoomed = zoomWindow(start.window, at, 1 / scale, limits);
  // the fingers' drift pans at the zoomed window's scale, so the instant under them stays there
  const shift = -(focalX - start.focalX) * msPerPx(zoomed, start.width);

  return { from: zoomed.from + shift, to: zoomed.to + shift };
}
