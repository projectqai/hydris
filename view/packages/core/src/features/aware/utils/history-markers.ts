import { HistoryEventKind } from "@projectqai/proto/history";

import type { HistoryMarker } from "../store/history-store";

export function markerNear(markers: HistoryMarker[], at: number, tolerance: number) {
  let best: HistoryMarker | null = null;

  for (const m of markers) {
    const d = Math.abs(m.t - at);

    if (d <= tolerance && (!best || d < Math.abs(best.t - at))) best = m;
  }

  return best;
}

export const MARKER_LABELS: Record<HistoryEventKind, string> = {
  [HistoryEventKind.HistoryEventKindInvalid]: "",
  [HistoryEventKind.HistoryEventKindTrackNew]: "Track new",
  [HistoryEventKind.HistoryEventKindTrackLost]: "Track lost",
  [HistoryEventKind.HistoryEventKindAlert]: "Alert",
  [HistoryEventKind.HistoryEventKindSensor]: "Sensor status",
  [HistoryEventKind.HistoryEventKindLate]: "Late",
};
