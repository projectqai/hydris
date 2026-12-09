import { HistoryTimeline } from "@projectqai/proto/history";
import { describe, expect, it } from "vitest";

import { fmtMs, stalls, syncLabel } from "./sync-label";

const fresh = HistoryTimeline.HistoryTimelineFresh;
const accepted = HistoryTimeline.HistoryTimelineAccepted;

describe("syncLabel", () => {
  it("says the node's delay while live cameras play synced", () => {
    expect(syncLabel(fresh, 400, false, [35, 350])).toEqual({
      text: "synced 400ms",
      stalled: false,
    });
  });

  it("says stalled with the whole drift once a camera is too late, however large", () => {
    expect(syncLabel(fresh, 2000, false, [35, 1960])).toEqual({
      text: "stalled (1.9s drift)",
      stalled: true,
    });
    expect(syncLabel(fresh, 2000, false, [40, 3440]).text).toBe("stalled (3.4s drift)");
    // one camera: how late it is
    expect(syncLabel(fresh, 2000, false, [4200]).text).toBe("stalled (4.2s drift)");
  });

  it("says synced without a delay when none is known, or replaying", () => {
    expect(syncLabel(fresh, null, false).text).toBe("synced");
    expect(syncLabel(fresh, 400, true, [35, 5000]).text).toBe("synced");
  });

  it("says unsynchronized, with the drift between the cameras when known", () => {
    expect(syncLabel(accepted, null, false, [35, 181])).toEqual({
      text: "unsynchronized (146ms drift)",
      stalled: false,
    });
    expect(syncLabel(accepted, null, false, [35]).text).toBe("unsynchronized");
    expect(syncLabel(accepted, null, true, [35, 181]).text).toBe("unsynchronized");
  });
});

describe("stalls", () => {
  it("is a camera the server cannot wait for", () => {
    expect(stalls(1900)).toBe(false);
    expect(stalls(1950)).toBe(true);
  });
});

describe("fmtMs", () => {
  it("reads short", () => {
    expect(fmtMs(146.4)).toBe("146ms");
    expect(fmtMs(3440)).toBe("3.4s");
  });
});
