import { type Timestamp, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { HistoryTimeline } from "@projectqai/proto/history";
import { ClassificationIdentity } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

const lanes = vi.fn();
const range = vi.fn();
const histogram = vi.fn();

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: {
    watchEntities: () => ({
      [Symbol.asyncIterator]: () => ({ next: () => new Promise(() => {}) }),
    }),
    getLocalNode: () => new Promise(() => {}),
    getEntity: () => new Promise(() => {}),
  },
  historyClient: {
    lanes: (...args: unknown[]) => lanes(...args),
    range: (...args: unknown[]) => range(...args),
    histogram: (...args: unknown[]) => histogram(...args),
  },
}));

// the toast library does not load under node
vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn(), info: vi.fn() } }));

import { useHistoryStore } from "./history-store";

const T0 = Date.UTC(2026, 10, 23, 9, 41, 17, 250);

async function at(ms: number) {
  await vi.advanceTimersByTimeAsync(T0 + ms - Date.now());
  await vi.advanceTimersByTimeAsync(20);
}

const interval = (i: [number, number]) => ({
  from: timestampFromMs(i[0]),
  until: timestampFromMs(i[1]),
});

type Span = [number, number];

/**
 * `until` is the instant the request asked up to, in ms after T0, where the engine cuts what is
 * still alive.
 */
function engineAnswers(
  lanesUntil: (until: number) => { id: string; alive: Span[]; current: Span[] }[],
) {
  lanes.mockImplementation(async (req: { until: Timestamp }) => {
    const until = Number(req.until.seconds) * 1000 + req.until.nanos / 1e6 - T0;
    const at = (spans: Span[]) => spans.map(([a, b]) => interval([T0 + a, T0 + b]));

    return {
      nextPageToken: "",
      lanes: lanesUntil(until).map((lane) => ({
        entityId: lane.id,
        label: "Drone",
        identity: ClassificationIdentity.ClassificationIdentityUnknown,
        alive: at(lane.alive),
        current: at(lane.current),
        children: [],
      })),
    };
  });
}

// trk-7, alive and current for the last minute up to the answer
const trackedForAMinute = (until: number): { id: string; alive: Span[]; current: Span[] }[] => [
  { id: "trk-7", alive: [[-60_000, until]], current: [[-60_000, until]] },
];

const row = (id: string) => useHistoryStore.getState().lanes?.rows.find((r) => r.id === id);

const rel = (ivs: readonly [number, number][] | undefined) =>
  ivs?.map(([a, b]) => [a - T0, b - T0]);

let hide: () => void;

beforeEach(() => {
  vi.useFakeTimers({ now: T0 - 5_000 });
  lanes.mockReset();
  range.mockReset().mockReturnValue(new Promise(() => {}));
  histogram.mockReset().mockReturnValue(new Promise(() => {}));
  useHistoryStore.setState({
    anchor: null,
    timeline: HistoryTimeline.HistoryTimelineFresh,
    windowId: "5m",
    range: null,
    min: T0 - 3_600_000,
    lanes: null,
    openDetectors: [],
    lanesError: null,
  });
});

afterEach(() => {
  hide?.();
  vi.useRealTimers();
});

// the timeline with its rows, as the pane shows them
function showTimeline() {
  const hideTimeline = useHistoryStore.getState().show("timeline");
  const hideRows = useHistoryStore.getState().show("rows");

  hide = () => {
    hideRows();
    hideTimeline();
  };
}

async function showRowsAtT0() {
  await vi.advanceTimersByTimeAsync(T0 - Date.now());
  showTimeline();
  await vi.advanceTimersByTimeAsync(0);
}

describe("the rows at the live edge", () => {
  it("show a track the engine reports from the next poll on", async () => {
    range.mockResolvedValue({ min: timestampFromMs(T0 - 3_600_000) });
    histogram.mockResolvedValue({ bucketMs: 10_000, buckets: [], events: [] });
    engineAnswers(trackedForAMinute);
    await showRowsAtT0();

    expect(row("trk-9")).toBeUndefined();

    engineAnswers((until) => [
      ...trackedForAMinute(until),
      { id: "trk-9", alive: [[1_000, until]], current: [[1_000, until]] },
    ]);
    await at(3_000);

    expect(rel(row("trk-9")?.alive)?.[0]?.[0]).toBe(1_000);
  });
});

describe("the timeline shown again", () => {
  it("reads its window at once, not after a read left open when it was closed", async () => {
    range.mockResolvedValue({ min: timestampFromMs(T0 - 3_600_000) });
    engineAnswers(trackedForAMinute);
    await showRowsAtT0();
    await at(1_000);
    hide();
    histogram.mockClear().mockResolvedValue({ bucketMs: 10_000, buckets: [], events: [] });
    await at(2_000);
    showTimeline();
    await at(2_500);

    expect(histogram).toHaveBeenCalled();
  });
});

describe("the rows of a window in the past", () => {
  const bars = (changes: number) => ({
    bucketMs: 10_000,
    buckets: [{ from: timestampFromMs(T0 - 200_000), changes, detections: 0, late: 0 }],
    events: [],
  });

  async function holdAPastWindow() {
    range.mockResolvedValue({ min: timestampFromMs(T0 - 3_600_000) });
    histogram.mockResolvedValue(bars(4));
    engineAnswers(trackedForAMinute);
    await showRowsAtT0();
    useHistoryStore.getState().setRange({ from: T0 - 240_000, to: T0 - 60_000 });
    await at(1_000);
    lanes.mockClear();
  }

  it("are not asked for again while the window and its bars stay the same", async () => {
    await holdAPastWindow();
    await at(20_000);

    expect(lanes).not.toHaveBeenCalled();
  });

  it("are asked for again once a change lands in the window", async () => {
    await holdAPastWindow();
    histogram.mockResolvedValue(bars(5));
    await at(6_000);

    expect(lanes).toHaveBeenCalledTimes(1);
  });

  it("are asked for again after 30 s, for a late change before the window that its bars miss", async () => {
    await holdAPastWindow();
    await at(32_000);

    expect(lanes).toHaveBeenCalledTimes(1);
  });
});
