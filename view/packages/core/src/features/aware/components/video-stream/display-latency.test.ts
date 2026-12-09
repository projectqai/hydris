import { describe, expect, it } from "vitest";

import { captureTimeOf, median } from "./display-latency";

// 2026-11-22 17:00 UTC, as unix and as NTP ms
const UNIX = 1795366800000;
const NTP = UNIX + 2208988800000;

describe("captureTimeOf", () => {
  it("is the source's capture time for its own frame", () => {
    expect(captureTimeOf(1000, { rtpTimestamp: 1000, captureTimestamp: NTP })).toBe(UNIX);
  });

  it("goes by the 90 kHz RTP clock for older and newer frames", () => {
    const source = { rtpTimestamp: 900_000, captureTimestamp: NTP };
    expect(captureTimeOf(900_000 - 1500, source)).toBeCloseTo(UNIX - 1000 / 60);
    expect(captureTimeOf(900_000 + 9000, source)).toBe(UNIX + 100);
  });

  it("is not thrown by the 32-bit RTP timestamp wrapping", () => {
    const source = { rtpTimestamp: 0xffff_ff00, captureTimestamp: NTP };
    // 0x100 + 0x80 ticks later, past the wrap
    expect(captureTimeOf(0x80, source)).toBeCloseTo(UNIX + 0x180 / 90);
    expect(captureTimeOf(0xffff_ff00, { rtpTimestamp: 0x80, captureTimestamp: NTP })).toBeCloseTo(
      UNIX - 0x180 / 90,
    );
  });
});

describe("median", () => {
  it("is the middle value, or between the two", () => {
    expect(median([3, 1, 2])).toBe(2);
    expect(median([4, 1, 3, 2])).toBe(2.5);
  });
});
