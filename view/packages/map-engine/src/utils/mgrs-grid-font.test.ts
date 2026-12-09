import { afterEach, expect, it, vi } from "vitest";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.resetModules();
});

it("adds each character's own width, so a proportional fallback font still fits", async () => {
  const measureText = (char: string) => ({ width: char === "1" ? 40 : 70 });

  vi.stubGlobal("document", {
    createElement: () => ({ getContext: () => ({ font: "", measureText }) }),
  });

  const { mgrsTextWidth } = await import("./mgrs-grid-font");

  expect(mgrsTextWidth("11", 10)).toBeCloseTo(8, 9);
  expect(mgrsTextWidth("1W\n1", 10)).toBeCloseTo(11, 9);
});
