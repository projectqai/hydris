import { describe, expect, it } from "vitest";

import { storagePercent } from "./storage-percent";

describe("storagePercent", () => {
  it("shows a recording that is starting", () => {
    expect(storagePercent(0, 100)).toBe("0");
    expect(storagePercent(158 * 2 ** 20, 71 * 2 ** 30)).toBe("0.2");
    expect(storagePercent(1, 2 ** 40)).toBe("<0.1");
    expect(storagePercent(5, 100)).toBe("5.0");
  });
  it("rounds from 10% and caps at 100%", () => {
    expect(storagePercent(426, 1000)).toBe("43");
    expect(storagePercent(2000, 1000)).toBe("100");
  });
  it("has no budget", () => {
    expect(storagePercent(5, 0)).toBe("0");
  });
});
