import { describe, expect, it } from "vitest";

import { nextClockTick } from "./use-clock";

// 2026-06-10T08:15:42.000Z
const WHOLE = 1_781_079_342_000;

describe("top-bar clock ticks", () => {
  it("shows the current second at every moment, mounted 0.8 s past a second", () => {
    const mount = WHOLE + 800;
    const lags: number[] = [];
    let shown = mount;
    let next = nextClockTick(mount);

    for (let t = mount; t < mount + 5_000; t += 50) {
      while (next <= t) {
        shown = next;
        next = nextClockTick(shown);
      }

      if (Math.floor(shown / 1000) !== Math.floor(t / 1000)) lags.push(t - mount);
    }

    expect(lags, "moments that showed the previous second").toEqual([]);
  });
});
