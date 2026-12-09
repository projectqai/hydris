import { type Timestamp, timestampFromMs, timestampMs } from "@bufbuild/protobuf/wkt";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

const { appState } = vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);

  const listeners = new Set<(state: string) => void>();

  return {
    appState: {
      current: "active",
      listeners,
      set(next: string) {
        this.current = next;

        for (const listener of listeners) listener(next);
      },
    },
  };
});

vi.mock("react-native", () => ({
  Platform: { OS: "android" },
  AppState: {
    get currentState() {
      return appState.current;
    },
    addEventListener: (_type: string, listener: (state: string) => void) => {
      appState.listeners.add(listener);

      return { remove: () => appState.listeners.delete(listener) };
    },
  },
}));

const snapshot = vi.fn<(req: { at: Timestamp }) => Promise<{ at: Timestamp; entities: [] }>>();

// each playing stream the engine is asked for
const playing = vi.fn<(req: { at: Timestamp }) => void>();
const range = vi.fn();
const histogram = vi.fn();

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn(), info: vi.fn() } }));

vi.mock("../../../lib/api/use-chat", () => ({ ensureLocalNode: () => new Promise(() => {}) }));

vi.mock("../../../lib/api/world-client", () => ({
  // the media session, which the hidden app suspends, reads baseUrl
  baseUrl: "http://engine.test",
  worldClient: {
    getLocalNode: () => new Promise(() => {}),
    listEntities: () => new Promise(() => {}),
    watchEntities: () => ({
      [Symbol.asyncIterator]: () => ({ next: () => new Promise(() => {}) }),
    }),
  },
  historyClient: {
    // Paused, a replay sends the world at the instant once. Playing, it stays open until closed.
    replay: (req: { at: Timestamp; speed?: number }, options?: { signal?: AbortSignal }) => ({
      async *[Symbol.asyncIterator]() {
        if (req.speed === 0) {
          yield await snapshot(req);

          return;
        }

        playing(req);
        await new Promise((resolve) => options?.signal?.addEventListener("abort", resolve));
      },
    }),
    range: (...a: unknown[]) => range(...a),
    histogram: (...a: unknown[]) => histogram(...a),
  },
}));

import { fmtAgo, nextAgoChange } from "@hydris/ui/lib/time-format";

import { tickAt } from "../../../lib/tick-at";
import { useEntityStore } from "./entity-store";
import { followAppVisibility } from "./follow-app-visibility";
import { PLAY_FROM_LIVE_INSET_MS, playhead, useHistoryStore } from "./history-store";

const NOW = Date.UTC(2026, 10, 16, 15, 4, 37);
const SECOND = 1_000;
const MIN = 60 * SECOND;

const RANGE = {
  bytes: 3n,
  budgetBytes: 9n,
  streamBytes: 0n,
  streamBudgetBytes: 0n,
  paused: false,
};

const history = () => useHistoryStore.getState();
const asked = () => snapshot.mock.calls.map(([req]) => timestampMs(req.at));
const played = () => playing.mock.calls.map(([req]) => timestampMs(req.at));
const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);

// timers that could not run for `ms` (a busy or frozen JS thread) fire once, late; vi has no
// jump, so it is taken from the fake clock the faked setTimeout carries
function freeze(ms: number) {
  (setTimeout as unknown as { clock: { jump: (ms: number) => void } }).clock.jump(ms);
}

// a snapshot answers only when the test lets it
function holdReplies() {
  const waiting: (() => void)[] = [];
  snapshot.mockImplementation(
    ({ at }: { at: Timestamp }) =>
      new Promise((resolve) => waiting.push(() => resolve({ at, entities: [] }))),
  );

  return async () => {
    while (waiting.length > 0) {
      for (const answer of waiting.splice(0)) answer();

      await wait(20);
    }
  };
}

function polling(start: () => () => void) {
  onTestFinished(start());
}

// a seeded generator, so a failing run can be replayed from its seed
function mulberry32(seed: number) {
  let a = seed;

  return () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;

    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

beforeEach(() => {
  vi.useFakeTimers({
    now: NOW,
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "performance"],
  });
  snapshot
    .mockReset()
    .mockImplementation(({ at }: { at: Timestamp }) => Promise.resolve({ at, entities: [] }));
  playing.mockReset();
  range.mockReset().mockResolvedValue(RANGE);
  histogram.mockReset().mockResolvedValue({ bucketMs: 10_000, buckets: [], events: [] });
  appState.current = "active";
  useEntityStore.getState().reset();
  useHistoryStore.setState({
    anchor: null,
    speed: 10,
    windowId: "15m",
    range: null,
    min: null,
    available: null,
    drag: { held: false },
  });
});

afterEach(() => {
  history().goLive();
  appState.listeners.clear();
  vi.useRealTimers();
});

describe("the playback clock", () => {
  it.each([1, 10, 60] as const)(
    "is exactly start + elapsed × rate after ten minutes at %i×",
    async (rate) => {
      const start = NOW - 10 * MIN * rate - 5 * MIN - 3_217;
      history().setSpeed(rate);
      history().seek(start);
      history().play();
      const playedFrom = performance.now();

      // drawn every frame from the anchor: sampled off the step grid
      for (let sample = 0; sample < 81; sample++) {
        await wait(7_331);

        const elapsed = performance.now() - playedFrom;

        expect(playhead(), `frame at ${sample}`).toBe(start + elapsed * rate);
      }

      await wait(10 * MIN - (performance.now() - playedFrom));

      expect(playhead()).toBe(start + 10 * MIN * rate);
      expect(played(), "the engine plays one stream, from where play started").toEqual([start]);
    },
  );

  it("keeps the instant through a rate change, and plays from a seek afresh", async () => {
    const start = NOW - 47 * MIN - 1_313;
    const sought = NOW - 33 * MIN - 2_909;
    history().seek(start);
    history().play();
    await wait(3_137);

    expect(playhead(), "3.137 s at 10×").toBe(start + 31_370);

    history().setSpeed(1);
    await wait(2_011);

    expect(playhead(), "then 2.011 s at 1×").toBe(start + 31_370 + 2_011);

    history().seek(sought);
    await wait(1_503);

    expect(playhead(), "1.503 s at 1× from the seek").toBe(sought + 1_503);
  });

  it("plays at most a second per step after a frozen JS thread, and the engine from there", async () => {
    const start = NOW - 70 * MIN - 2_222;
    history().seek(start);
    history().play();
    await wait(1_000);
    freeze(30_000);
    await wait(250);

    expect(playhead(), "one second of play, then on from there").toBe(start + 22_500);
    expect(played(), "a new stream from the clock").toEqual([start, start + 20_000]);
  });
});

describe("pressing play and pause", () => {
  it("does not start a clock when pause comes before the first instant is shown", async () => {
    const release = holdReplies();
    const playedFrom = Date.now() - 15 * MIN + PLAY_FROM_LIVE_INSET_MS;
    history().play();
    history().pause();
    await release();
    await wait(5_000);

    expect(history().anchor).toMatchObject({ recAt: playedFrom, paused: true });
    expect(new Set(asked()), "only the instant play started from").toEqual(new Set([playedFrom]));
    expect(useEntityStore.getState().historyAt).toBe(playedFrom);
  });

  it("keeps a speed change made while a seek is answered", async () => {
    const release = holdReplies();
    const sought = NOW - 26 * MIN - 1_717;
    history().seek(sought);
    history().setSpeed(60);
    await release();

    expect(history().anchor).toMatchObject({ recAt: sought, rate: 60, paused: true });
    expect(useEntityStore.getState().historyAt).toBe(sought);

    history().play();
    await wait(1_000);

    expect(playhead()).toBe(sought + 60_000);
  });

  it("shares one start between two play presses", async () => {
    const start = NOW - 61 * MIN - 3_030;
    history().seek(start);
    history().play();
    const started = history().anchor;
    history().play();

    expect(history().anchor, "the video is sent one start").toBe(started);

    await wait(2_000);

    expect(played(), "one stream").toEqual([start]);
    expect(playhead()).toBe(start + 20_000);
  });

  it("shows a drag while playing as snapshots, then plays on from where it is", async () => {
    const start = NOW - 52 * MIN - 1_919;
    const dragged = NOW - 40 * MIN - 2_727;
    history().seek(start);
    history().play();
    await wait(1_000);
    history().setDragging(true);
    history().seek(dragged);
    await wait(500);

    expect(played(), "no stream while dragging").toEqual([start]);
    expect(asked()).toContain(dragged);

    history().setDragging(false);
    await wait(0);

    expect(played(), "one stream from where playing got to").toEqual([start, dragged + 5_000]);
  });

  it("asks for the newest of many instants chosen within one frame", async () => {
    const release = holdReplies();
    const chosen = Array.from({ length: 12 }, (_, i) => NOW - 40 * MIN + i * 7_919);
    history().seek(NOW - 44 * MIN);
    await wait(0);
    snapshot.mockClear();

    for (const at of chosen) history().seek(at);

    await release();

    expect(asked(), "one request, for the last instant").toEqual([chosen.at(-1)]);
    expect(useEntityStore.getState().historyAt).toBe(chosen.at(-1));
  });
});

describe("what the video follows", () => {
  it("stays put while playing", async () => {
    history().seek(NOW - 40 * MIN);
    history().play();
    const anchors = new Set([history().anchor]);
    onTestFinished(useHistoryStore.subscribe((state) => anchors.add(state.anchor)));
    await wait(10_000);

    expect(anchors.size, "seeks sent to the video while playing").toBe(1);
  });
});

describe("playback on a slow device", () => {
  it.each([1, 2, 3, 4, 5, 6, 7, 8])(
    "is exactly start + elapsed × rate under late and batched timers (seed %i)",
    async (seed) => {
      const random = mulberry32(seed);
      const rate = ([1, 10, 60] as const)[seed % 3]!;
      const start = NOW - 4 * 60 * MIN - 17_311;
      history().setSpeed(rate);
      history().seek(start);
      history().play();
      const playedFrom = performance.now();

      for (let i = 0; i < 60; i++) {
        await wait(Math.floor(random() * 200));
        // late by up to 0.7 s, so no step waits more than the 1 s clamp
        freeze(Math.floor(random() * 700));
        await wait(0);

        expect(playhead(), `after timer ${i}`).toBe(
          start + (performance.now() - playedFrom) * rate,
        );
      }

      expect(played(), "one stream, never restarted").toEqual([start]);
    },
  );
});

describe("the recorder poll", () => {
  it("keeps the recorder indicator through a single failed poll", async () => {
    polling(() => history().show("indicator"));
    await wait(0);

    expect(history().available).toBe(true);

    range.mockRejectedValueOnce(new Error("unavailable"));
    await wait(5_000);

    expect(history().available, "one failed poll").toBe(true);

    range.mockRejectedValueOnce(new Error("unavailable"));
    await wait(5_000);

    expect(history().available, "a second failed poll in a row").toBe(false);

    await wait(5_000);

    expect(history().available, "answered again").toBe(true);
  });

  it("asks the recorder once a poll for the timeline and the indicator together", async () => {
    range.mockResolvedValue({ ...RANGE, min: timestampFromMs(NOW - 70 * MIN) });
    polling(() => history().show("indicator"));
    polling(() => history().show("overview"));
    polling(() => history().show("timeline"));
    await wait(0);
    range.mockClear();
    await wait(20_000);

    const spans = histogram.mock.calls.map(([req]) =>
      Math.round((timestampMs(req.until) - timestampMs(req.from)) / MIN),
    );

    // A 15 minute window is read every 1.8 s, the whole recording every 5 s. The bars counted here
    // include the first read, which came before the recorder's calls were cleared.
    expect(range).toHaveBeenCalledTimes(11);
    expect(
      spans.filter((span) => span === 15),
      "the timeline still gets its bars",
    ).toHaveLength(12);
    expect(
      spans.filter((span) => span === 70),
      "and the overview the whole recording",
    ).toHaveLength(4);
  });
});

describe("a window answer that never comes", () => {
  it("is asked for again after a while, so the timeline does not stop", async () => {
    range.mockResolvedValue({ ...RANGE, min: timestampFromMs(NOW - 70 * MIN) });
    polling(() => history().show("timeline"));
    await wait(0);
    histogram.mockReset().mockReturnValue(new Promise(() => {}));
    await wait(40_000);

    const spans = histogram.mock.calls.map(([req]) =>
      Math.round((timestampMs(req.until) - timestampMs(req.from)) / MIN),
    );

    // the store reads the 15 minute window every 1.8 s and gives up on a read still open after 15 s
    expect(spans.filter((span) => span === 15)).toHaveLength(3);
  });
});

describe("zooming and panning", () => {
  it("loads the newest of many ranges chosen within one frame, once", async () => {
    useHistoryStore.setState({ min: NOW - 3 * 60 * MIN });

    const chosen = Array.from({ length: 9 }, (_, i) => ({
      from: NOW - 150 * MIN + i * 7_331,
      to: NOW - 121 * MIN + i * 7_331,
    }));

    for (const window of chosen) history().setRange(window);

    await wait(100);

    const asked = histogram.mock.calls.map(([req]) => [
      timestampMs(req.from),
      timestampMs(req.until),
    ]);

    expect(asked, "one request, for the last range").toEqual([[chosen[8]!.from, chosen[8]!.to]]);
  });

  it("keeps a chosen range when the answer for the window before it comes", async () => {
    range.mockResolvedValue({ ...RANGE, min: timestampFromMs(NOW - 3 * 60 * MIN) });
    const answers: (() => void)[] = [];
    histogram.mockImplementation(
      () =>
        new Promise((resolve) =>
          answers.push(() => resolve({ bucketMs: 10_000, buckets: [], events: [] })),
        ),
    );
    void history().refresh();
    await wait(0);

    const chosen = { from: NOW - 140 * MIN - 4_417, to: NOW - 109 * MIN - 4_417 };
    history().setRange(chosen);
    answers.shift()!();
    await wait(0);

    expect([history().start, history().end]).toEqual([chosen.from, chosen.to]);
  });
});

describe("a hidden app", () => {
  it("pauses and holds playback and stops polling until it is shown again", async () => {
    onTestFinished(followAppVisibility());
    polling(() => history().show("indicator"));
    history().setSpeed(60);
    history().seek(NOW - 90 * MIN - 4_321);
    history().play();
    await wait(1_130);

    appState.set("background");
    await wait(100);
    const held = history().anchor;
    snapshot.mockClear();
    range.mockClear();
    await wait(10 * MIN);

    expect(held, "held where it was when hidden").toMatchObject({
      recAt: NOW - 90 * MIN - 4_321 + 1_130 * 60,
      paused: true,
    });
    expect(useEntityStore.getState().historyAt, "the map shows where it holds").toBe(held?.recAt);
    expect(snapshot, "no playback step while hidden").not.toHaveBeenCalled();
    expect(range, "no poll while hidden").not.toHaveBeenCalled();

    appState.set("active");
    await wait(1_000);

    expect(history().anchor, "the instant is unchanged on return").toBe(held);
    expect(range, "polls again on return").toHaveBeenCalled();
  });
});

describe("the age label", () => {
  // what the label shows when each tick of its timer fires, with the timer late on purpose
  it("changes when the rounded age does, also after a late timer", async () => {
    const since = NOW - 3 * MIN - 271;
    const shown: { at: number; label: string }[] = [];
    const show = (now: number) => shown.push({ at: now, label: fmtAgo(now - since) });
    onTestFinished(tickAt((now) => nextAgoChange(since, now), show));
    await wait(4_300);
    freeze(2_700);
    await wait(3_000);

    const stale = shown.filter((tick, i) => i > 0 && tick.label === shown[i - 1]!.label);

    const offBoundary = shown
      .slice(1)
      .filter(({ at }) => at !== NOW + 7_000 && (at - since) % SECOND !== SECOND / 2);

    expect(stale, "ticks that changed nothing").toEqual([]);
    expect(offBoundary, "ticks between label changes, but the late one").toEqual([]);
    expect(shown.at(-1)?.label).toBe(fmtAgo(Date.now() - since));
    expect(shown.length).toBeGreaterThan(8);
  });
});
