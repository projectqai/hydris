import { useEffect, useState } from "react";

import { tickAt } from "./tick-at";

// Rounded up, so 0 shows only once `until` is reached.
export function secondsLeft(until: number, now: number): number {
  return Math.max(0, Math.ceil((until - now) / 1000));
}

// The remaining whole seconds change only on whole seconds counted back from `until`.
export function nextCountdownTick(until: number, now: number): number {
  return until - (Math.ceil((until - now) / 1000) - 1) * 1000;
}

export function useNowUntil(until: number | undefined): number {
  const [now, setNow] = useState(Date.now);

  useEffect(() => {
    if (!until) return;

    const next = (current: number) => (current >= until ? null : nextCountdownTick(until, current));

    return tickAt(next, setNow);
  }, [until]);

  return now;
}
