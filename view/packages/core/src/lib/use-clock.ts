import { useEffect, useState } from "react";

import { tickAt } from "./tick-at";

// The shown second changes only on a whole second of the wall clock.
export function nextClockTick(now: number): number {
  return (Math.floor(now / 1000) + 1) * 1000;
}

export function useClock(): number {
  const [now, setNow] = useState(Date.now);

  useEffect(() => tickAt(nextClockTick, setNow), []);

  return now;
}
