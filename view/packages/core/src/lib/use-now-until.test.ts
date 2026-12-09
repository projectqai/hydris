import { describe, expect, it } from "vitest";

import { formatUntil } from "../features/aware/utils/format-entity";
import { nextCountdownTick, secondsLeft } from "./use-now-until";

// 2026-06-10T08:16:12.000Z, the end of a 30 s wait that started 0.655 s before the countdown mounted
const UNTIL = 1_781_079_372_000;

const LABELS = [
  ["cooldown", (now: number) => String(secondsLeft(UNTIL, now))],
  ["mode picker", (now: number) => formatUntil(UNTIL, now, () => "clock")],
] as const;

describe("countdown ticks", () => {
  it.each(LABELS)("%s shows the current label at every moment", (_name, label) => {
    const mount = UNTIL - 29_345;
    const wrong: string[] = [];
    let shown = mount;

    for (let t = mount; t < UNTIL + 2_000; t += 25) {
      while (shown < UNTIL && nextCountdownTick(UNTIL, shown) <= t) {
        shown = nextCountdownTick(UNTIL, shown);
      }

      if (label(shown) !== label(t) && wrong.length < 3) {
        wrong.push(`${t - UNTIL} ms: shows ${label(shown)}, should be ${label(t)}`);
      }
    }

    expect(wrong).toEqual([]);
  });

  it.each(LABELS)("%s reaches 0 only at the end", (_name, label) => {
    expect(label(UNTIL - 400)).not.toMatch(/^0s?$/);
    expect(label(UNTIL)).toMatch(/^0s?$/);
  });
});
