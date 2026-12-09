import { describe, expect, it } from "vitest";

import { type HistoryAnchor, lineInstant } from "./history-anchor";

const REC = 1_763_290_417_311;

// app clock of the anchor
const WALL = 81_233.5;

const anchor = (paused: boolean): HistoryAnchor => ({
  recAt: REC,
  wallAt: WALL,
  rate: 10,
  paused,
  generation: 4,
});

// the map shows an instant the engine served, earlier than the one asked for
const SERVED = REC - 43_170;

describe("the timeline's line", () => {
  it("marks the served instant while playing, never ahead of the map", () => {
    expect(lineInstant(anchor(false), SERVED, null)).toBe(SERVED);
  });

  it("marks the served instant while paused, not the one asked for", () => {
    expect(lineInstant(anchor(true), SERVED, null)).toBe(SERVED);
  });

  it("marks the asked instant until one is served", () => {
    expect(lineInstant(anchor(true), null, null)).toBe(REC);
    expect(lineInstant(anchor(false), null, null)).toBe(REC);
  });

  it("follows the instant being chosen over everything else", () => {
    const chosen = REC + 222_901;

    expect(lineInstant(anchor(false), SERVED, chosen)).toBe(chosen);
    expect(lineInstant(null, null, chosen)).toBe(chosen);
  });

  it("draws no line while live", () => {
    expect(lineInstant(null, null, null)).toBeNull();
  });
});
