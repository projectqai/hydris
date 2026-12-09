import { describe, expect, it } from "vitest";

import { drawnWidth, drawnWindow, pxAt } from "../lib/time-window";
import { contentTransform, shownGlyphs, type TimeTrackGlyph } from "./time-track-paint";

const FROM = 1_763_296_123_456;

// 1 s per px on a 900 px track
const WINDOW = { from: FROM, to: FROM + 900_000 };
const at = (px: number) => FROM + px * 1_000;

const glyph = (px: number, rank: number): TimeTrackGlyph => ({
  at: at(px),
  figure: "square",
  rank,
  paints: [{ color: "red" }],
});

const drawnAt = (glyphs: TimeTrackGlyph[], window = WINDOW) =>
  shownGlyphs(glyphs, window, 900, 2).map((shown) => (shown.glyph.at - FROM) / 1_000);

describe("shownGlyphs", () => {
  it("draws the highest rank where glyphs crowd, each at its own instant", () => {
    const glyphs = [glyph(147, 1), glyph(301, 2), glyph(302, 4), glyph(303, 3), glyph(611, 3)];

    expect(drawnAt(glyphs)).toEqual([147, 302, 611]);
  });

  it("keeps the glyph a crowd shows while the window pans by part of a glyph", () => {
    // two glyphs 5 px apart, the lower rank first
    const glyphs = [glyph(611, 1), glyph(616, 2)];

    const panned = [0, 3, 6, 9].map((px) =>
      drawnAt(glyphs, { from: WINDOW.from + px * 1_000, to: WINDOW.to + px * 1_000 }),
    );

    expect(new Set(panned.map(String))).toEqual(new Set(["616"]));
  });
});

describe("content drawn past the edges", () => {
  it("lands where the track shows each instant, settled, zoomed in, zoomed out and panned", () => {
    const drawn = drawnWindow(WINDOW);
    const drawingWidth = drawnWidth(900);
    const instants = [at(-311), at(147), at(1_093)];

    const shownWindows = [
      WINDOW,
      { from: at(130), to: at(470) },
      { from: at(-350), to: at(1_270) },
      { from: at(-240), to: at(660) },
    ];

    for (const shown of shownWindows) {
      const { scale, translate } = contentTransform(drawn, shown, 900, drawingWidth);

      for (const instant of instants) {
        const onScreen = translate + pxAt(drawn, drawingWidth, instant) * scale;

        expect(onScreen).toBeCloseTo(pxAt(shown, 900, instant), 6);
      }
    }
  });
});
