import { describe, expect, it } from "vitest";

import {
  formatCompactRelativeTime,
  formatRelativeTime,
} from "../features/aware/utils/format-metrics";
import { type Timestamp, timestampToMs } from "./api/use-track-utils";
import { nextElapsedChange } from "./use-now-since";

// 2026-06-10T08:15:42.700Z: off the whole second, with no DST change in the 26 hours sampled.
const STAMP: Timestamp = { seconds: 1_781_079_342n, nanos: 700_000_000 };
const SINCE = timestampToMs(STAMP);
const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;

function sampleTimes(start: number): number[] {
  const times = new Set<number>();

  for (let t = start; t < SINCE + 3 * MINUTE; t += 37) times.add(t);

  for (let t = start; t < SINCE + 26 * HOUR; t += 997) times.add(t);

  for (let k = 0; k <= 180; k++) [-1, 0, 1].forEach((d) => times.add(SINCE + k * SECOND + d));

  for (let k = 1; k <= 120; k++) [-1, 0, 1].forEach((d) => times.add(SINCE + k * MINUTE + d));

  for (let k = 1; k <= 26; k++) [-1, 0, 1].forEach((d) => times.add(SINCE + k * HOUR + d));

  return [...times].filter((t) => t >= start).sort((a, b) => a - b);
}

// The hook shows the label as of its last tick. Ticks start at mount and follow nextElapsedChange.
function shownVersusTrue(format: (ts: Timestamp, now: number) => string, start: number) {
  const mismatches: string[] = [];
  let tick = start;
  let next = nextElapsedChange(SINCE, tick);
  let ticks = 0;

  for (const t of sampleTimes(start)) {
    while (next <= t) {
      tick = next;
      next = nextElapsedChange(SINCE, tick);
      ticks++;

      if (next <= tick) return { mismatches: [`no progress at ${tick - SINCE} ms`], ticks };
    }

    const shown = format(STAMP, tick);
    const actual = format(STAMP, t);

    if (shown !== actual && mismatches.length < 5) {
      mismatches.push(`at ${t - SINCE} ms shows "${shown}", should be "${actual}"`);
    }
  }

  return { mismatches, ticks };
}

describe("relative time labels with useNowSince ticks", () => {
  for (const [name, format] of [
    ["formatRelativeTime", formatRelativeTime],
    ["formatCompactRelativeTime", formatCompactRelativeTime],
  ] as const) {
    for (const [when, start] of [
      ["mounted with the timestamp", SINCE],
      ["mounted 12.345 s after it", SINCE + 12_345],
      ["timestamp 3 s in the future (clock skew)", SINCE - 3_000],
    ] as const) {
      it(`${name}: what shows always equals the current label, ${when}`, () => {
        const { mismatches, ticks } = shownVersusTrue(format, start);

        expect(mismatches).toEqual([]);
        // ticks follow seconds, then minutes, then hours, not one per second for 26 hours
        expect(ticks).toBeLessThan(200);
      });
    }
  }
});

describe("formatRelativeTime", () => {
  it("counts whole elapsed seconds, not rounded ones", () => {
    expect(formatRelativeTime(STAMP, SINCE + 1_999)).toBe("1 second ago");
    expect(formatRelativeTime(STAMP, SINCE + 2_000)).toBe("2 seconds ago");
    expect(formatRelativeTime(STAMP, SINCE + 2 * MINUTE - 1)).toBe("1 minute ago");
  });

  it("counts from the timestamp's fraction of a second", () => {
    expect(formatRelativeTime(STAMP, SINCE + 999)).toBe("just now");
  });

  it("reads a timestamp from the future as just now", () => {
    expect(formatRelativeTime(STAMP, SINCE - 3_000)).toBe("just now");
  });
});

describe("formatCompactRelativeTime", () => {
  it("switches from now to seconds at 10 s and to minutes at 60 s", () => {
    expect(formatCompactRelativeTime(STAMP, SINCE + 10 * SECOND - 1)).toBe("now");
    expect(formatCompactRelativeTime(STAMP, SINCE + 10 * SECOND)).toBe("10s ago");
    expect(formatCompactRelativeTime(STAMP, SINCE + MINUTE)).toBe("1m ago");
  });
});
