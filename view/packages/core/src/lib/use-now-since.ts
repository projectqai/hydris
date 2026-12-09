import { useEffect, useState } from "react";

import { type Timestamp, timestampToMs } from "./api/use-track-utils";
import { tickAt } from "./tick-at";

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

// The next moment the whole seconds, minutes, hours or days elapsed since `since` change. An
// elapsed-time label can change only at these moments.
export function nextElapsedChange(since: number, now: number): number {
  const elapsed = now - since;
  const unit = elapsed < MINUTE ? SECOND : elapsed < HOUR ? MINUTE : elapsed < DAY ? HOUR : DAY;

  return since + (Math.floor(elapsed / unit) + 1) * unit;
}

// The current time for an elapsed-time label ("15 seconds ago"), updated exactly when the label
// changes. Reading the clock during render would keep a stale label, because React reuses render
// output while its inputs stay the same (react.dev, "Components and Hooks must be pure").
export function useNowSince(timestamp: Timestamp | null | undefined): number {
  return useNowSinceMs(timestamp ? timestampToMs(timestamp) : undefined, nextElapsedChange);
}

// The same for a label of another format: `nextChange` says when it next changes.
export function useNowSinceMs(
  since: number | undefined,
  nextChange: (since: number, now: number) => number,
): number {
  const [now, setNow] = useState(Date.now);

  useEffect(() => {
    if (since === undefined) return;

    return tickAt((current) => nextChange(since, current), setNow);
  }, [since, nextChange]);

  return now;
}
