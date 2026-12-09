/** Where recorded time runs from: the recording time at a moment of the app's clock. */
export type HistoryAnchor = {
  /** recording time (ms) at wallAt */
  recAt: number;
  /** performance.now() when the anchor was set */
  wallAt: number;
  rate: number;
  paused: boolean;
  /** bumped by every seek, pause, rate change and play */
  generation: number;
};

// computed from the anchor every time, never accumulated, so playback cannot drift
export function playheadAt(anchor: HistoryAnchor, now: number): number {
  "worklet";

  if (anchor.paused) return anchor.recAt;

  return anchor.recAt + Math.round((now - anchor.wallAt) * anchor.rate);
}

/**
 * The instant the timeline's line marks. That is the one the operator is choosing, else the
 * instant the map shows, also while playing, so the line never runs ahead of the map. Null while
 * live.
 */
export function lineInstant(
  anchor: HistoryAnchor | null,
  served: number | null,
  chosen: number | null,
): number | null {
  if (chosen !== null) return chosen;

  if (anchor === null) return null;

  return served ?? anchor.recAt;
}
