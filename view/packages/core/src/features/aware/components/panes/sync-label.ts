import { HistoryTimeline } from "@projectqai/proto/history";

// the most the server holds a frame back (maxSyncedDelay): a camera that
// needs that much or more cannot be kept in step, and the others wait
export const STALLED_MS = 2000;

// what the server adds to the slowest camera's latency (playoutMargin)
const MARGIN_MS = 50;

/** the names of the timelines, as the sync switch calls them: synced, every camera's frames and
 * every entity where they happened, in step; or unsynchronized, where this node had them */
export const TIMELINE_LABELS: Record<HistoryTimeline, string> = {
  [HistoryTimeline.HistoryTimelineUnspecified]: "synced",
  [HistoryTimeline.HistoryTimelineFresh]: "synced",
  [HistoryTimeline.HistoryTimelineAccepted]: "unsynchronized",
};

export type SyncLabel = { text: string; stalled: boolean };

// a duration, as short as it reads well: 146ms, 3.4s
export function fmtMs(ms: number): string {
  return ms < 1000 ? `${Math.round(ms)}ms` : `${(ms / 1000).toFixed(1)}s`;
}

// whether a camera this late holds the others up: it needs more than the
// server waits
export function stalls(latencyMs: number): boolean {
  return latencyMs + MARGIN_MS >= STALLED_MS;
}

// how far apart the cameras are as received: the slowest's latency less
// the fastest's; with one camera, how late it is. null when none is known.
function drift(latencies: number[]): number | null {
  if (latencies.length === 0) return null;

  const hi = Math.max(...latencies);

  return latencies.length === 1 ? hi : hi - Math.min(...latencies);
}

// what the sync switch says. Synced: the node's one delay while live
// cameras play in step, or "stalled" with the drift once a camera is too
// late to be kept in step, however large. Unsynchronized: the drift the
// cameras show at, as they arrive, when known. A replay has neither: its
// frames are placed where they were captured, or accepted.
export function syncLabel(
  timeline: HistoryTimeline,
  delayMs: number | null,
  replaying: boolean,
  latencies: number[] = [],
): SyncLabel {
  if (timeline === HistoryTimeline.HistoryTimelineAccepted) {
    const d = replaying || latencies.length < 2 ? null : drift(latencies);

    return {
      text: d == null ? "unsynchronized" : `unsynchronized (${fmtMs(d)} drift)`,
      stalled: false,
    };
  }

  if (replaying) return { text: "synced", stalled: false };

  if (latencies.some(stalls)) {
    const d = drift(latencies)!;

    return { text: `stalled (${fmtMs(d)} drift)`, stalled: true };
  }

  if (delayMs == null) return { text: "synced", stalled: false };

  return { text: `synced ${Math.round(delayMs)}ms`, stalled: false };
}
