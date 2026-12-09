import { describe, expect, it } from "vitest";

import { instantAtPx, panWindow, pinchWindow, wheelZoomFactor, zoomWindow } from "./time-window";

const MINUTE = 60_000;

// 10 min of a 3 h recording, not centred in it
const BOUNDS = { from: 1_763_290_000_000, to: 1_763_300_800_000 };
const WINDOW = { from: 1_763_296_000_000, to: 1_763_296_600_000 };
const LIMITS = { minSpan: MINUTE, bounds: BOUNDS };

// a quarter into the window
const ANCHOR = WINDOW.from + 150_000;

const shareOf = (window: { from: number; to: number }, at: number) =>
  (at - window.from) / (window.to - window.from);

describe("zoomWindow", () => {
  it("keeps the instant under the pointer where it is while zooming in", () => {
    const next = zoomWindow(WINDOW, ANCHOR, 0.4, LIMITS);

    expect(next).toEqual({ from: ANCHOR - 60_000, to: ANCHOR + 180_000 });
    expect(shareOf(next, ANCHOR)).toBe(0.25);
  });

  it("keeps the instant under the pointer where it is while zooming out", () => {
    const next = zoomWindow(WINDOW, ANCHOR, 3, LIMITS);

    expect(next).toEqual({ from: ANCHOR - 450_000, to: ANCHOR + 1_350_000 });
  });

  it("stops at the narrowest span with the instant under the pointer still in place", () => {
    const next = zoomWindow(WINDOW, ANCHOR, 0.01, LIMITS);

    expect(next.to - next.from).toBe(MINUTE);
    expect(shareOf(next, ANCHOR)).toBe(0.25);
  });

  it("stops at the bounds and shifts back inside them", () => {
    const nearEnd = { from: BOUNDS.to - 400_000, to: BOUNDS.to - 100_000 };
    const next = zoomWindow(nearEnd, nearEnd.to - 50_000, 4, LIMITS);

    expect(next).toEqual({ from: BOUNDS.to - 1_200_000, to: BOUNDS.to });
  });

  it("never grows past the bounds", () => {
    expect(zoomWindow(WINDOW, ANCHOR, 1_000, LIMITS)).toEqual(BOUNDS);
  });

  it("returns whole milliseconds for a fractional anchor and factor", () => {
    const next = zoomWindow(WINDOW, ANCHOR + 0.37, 0.731, LIMITS);

    expect(Number.isInteger(next.from)).toBe(true);
    expect(Number.isInteger(next.to)).toBe(true);
  });

  it("zooms around the nearest edge when the anchor lies outside the window", () => {
    const next = zoomWindow(WINDOW, WINDOW.to + 5 * MINUTE, 0.5, LIMITS);

    expect(next).toEqual({ from: WINDOW.to - 300_000, to: WINDOW.to });
  });

  it("returns the same window for a factor that is not a zoom", () => {
    for (const factor of [0, -2, Number.NaN, Number.POSITIVE_INFINITY]) {
      expect(zoomWindow(WINDOW, ANCHOR, factor, LIMITS)).toBe(WINDOW);
    }
  });

  it("returns the same window when a clamp leaves nothing to change", () => {
    const narrowest = { from: ANCHOR - 15_000, to: ANCHOR + 45_000 };

    expect(zoomWindow(narrowest, ANCHOR, 0.5, LIMITS)).toBe(narrowest);
  });
});

describe("panWindow", () => {
  it("moves the window by whole milliseconds and keeps its span", () => {
    expect(panWindow(WINDOW, -73_456.6, BOUNDS)).toEqual({
      from: WINDOW.from - 73_457,
      to: WINDOW.to - 73_457,
    });
  });

  it("stops at the start of the bounds without shrinking", () => {
    expect(panWindow(WINDOW, -2 * 60 * MINUTE, BOUNDS)).toEqual({
      from: BOUNDS.from,
      to: BOUNDS.from + 600_000,
    });
  });

  it("stops at the end of the bounds without shrinking", () => {
    expect(panWindow(WINDOW, 3 * 60 * MINUTE, BOUNDS)).toEqual({
      from: BOUNDS.to - 600_000,
      to: BOUNDS.to,
    });
  });
});

describe("wheelZoomFactor", () => {
  it("zooms out when scrolling down and in when scrolling up", () => {
    expect(wheelZoomFactor(30, 0)).toBeCloseTo(Math.exp(0.3));
    expect(wheelZoomFactor(-30, 0)).toBeCloseTo(Math.exp(-0.3));
  });

  it("counts a line as 16 px and a page as 400 px", () => {
    expect(wheelZoomFactor(3, 1)).toBeCloseTo(wheelZoomFactor(48, 0));
    expect(wheelZoomFactor(-0.1, 2)).toBeCloseTo(wheelZoomFactor(-40, 0));
  });

  it("zooms by at most twice either way in one event", () => {
    expect(wheelZoomFactor(240, 0)).toBe(2);
    expect(wheelZoomFactor(-3, 2)).toBe(0.5);
  });
});

describe("pinchWindow", () => {
  it("keeps the instant under the fingers there when the track starts right of the page's edge", () => {
    // the track starts 237 px into the page, so a pinch at page x 500 is at track px 263
    const start = { window: WINDOW, focalX: 500, left: 237, width: 800 };
    const underFingers = instantAtPx(WINDOW, 800, 263);

    // zoomed in 2.5 times while the fingers drift 60 px to the right
    const next = pinchWindow(start, 2.5, 560, LIMITS);

    expect(next.to - next.from).toBe(240_000);
    expect(instantAtPx(next, 800, 323)).toBe(underFingers);
  });
});
