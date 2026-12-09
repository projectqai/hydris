import { describe, expect, it } from "vitest";

import { formatBytes } from "./format-bytes";

describe("formatBytes", () => {
  it("formats across unit boundaries", () => {
    expect(formatBytes(512)).toBe("512 B");
    expect(formatBytes(1500)).toBe("1.5 kB");
    expect(formatBytes(5_000_000)).toBe("5.0 MB");
    expect(formatBytes(3_000_000_000)).toBe("3.0 GB");
  });
});
