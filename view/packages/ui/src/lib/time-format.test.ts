import { describe, expect, it } from "vitest";

import { fmtClock } from "./time-format";

describe("the clock label", () => {
  // in the viewer's time zone, as the label is
  const morning = new Date(2026, 10, 17, 8, 0, 0).getTime();

  it("dates an instant from yesterday, however recent", () => {
    expect(fmtClock(new Date(2026, 10, 16, 23, 0, 41).getTime(), morning)).toBe(
      "2026-11-16 23:00:41",
    );
  });

  it("shows only the time of an instant from today", () => {
    expect(fmtClock(new Date(2026, 10, 17, 0, 30, 9).getTime(), morning)).toBe("00:30:09");
  });
});
