import { describe, expect, it } from "vitest";

import { subKind } from "./types";

describe("subKind", () => {
  it("keeps timing and drawing apart", () => {
    expect(subKind("synced", true, false)).toBe("synced");
    expect(subKind("synced", false, false)).toBe("aligned");
    expect(subKind("live", false, false)).toBe("live");
    expect(subKind("live", true, false)).toBe("live-drawn");
  });

  it("replays with the recorded detections drawn in, or as recorded", () => {
    expect(subKind("synced", true, true)).toBe("replay");
    expect(subKind("live", false, true)).toBe("replay-live");
  });
});
