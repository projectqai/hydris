import { create } from "@bufbuild/protobuf";
import { type Timestamp, timestampFromMs, timestampMs } from "@bufbuild/protobuf/wkt";
import { createClient, createRouterTransport } from "@connectrpc/connect";
import {
  HistoryEventKind,
  type HistoryLanesRequest,
  HistoryService,
  HistoryTimeline,
} from "@projectqai/proto/history";
import {
  ClassificationIdentity,
  type Entity,
  EntityChange,
  EntitySchema,
} from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

// a seek's snapshot: the one response of a paused replay (speed 0)
const snapshot = vi.fn();
const histogram = vi.fn();
const range = vi.fn();
const lanes = vi.fn();
const replay = vi.fn();
const runTask = vi.fn();

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn(), info: vi.fn() } }));
vi.mock("../../../lib/api/world-client", () => ({
  worldClient: { runTask: (...a: unknown[]) => runTask(...a) },
  historyClient: {
    histogram: (...a: unknown[]) => histogram(...a),
    range: (...a: unknown[]) => range(...a),
    lanes: (...a: unknown[]) => lanes(...a),
    replay: (req: { speed?: number }, ...a: unknown[]) =>
      req.speed === 0
        ? {
            async *[Symbol.asyncIterator]() {
              yield await snapshot(req, ...a);
            },
          }
        : replay(req, ...a),
  },
}));

import { LANE_FILTER } from "./entity-filters";
import { RECORDER_SERVICE, useEntityStore } from "./entity-store";
import { lineAt, playhead, useHistoryStore } from "./history-store";
import { useSelectionStore } from "./selection-store";

const flush = async () => {
  for (let i = 0; i < 10; i++) await Promise.resolve();
};

const nextFrame = () => new Promise((resolve) => requestAnimationFrame(resolve));

beforeEach(() => {
  snapshot.mockReset();
  histogram.mockReset().mockResolvedValue({ bucketMs: 10_000, buckets: [], events: [] });
  range.mockReset().mockResolvedValue({});
  lanes.mockReset();
  replay.mockReset().mockImplementation(() => {
    throw new Error("unimplemented");
  });
  runTask.mockReset().mockResolvedValue({ status: 2 });
  useEntityStore.getState().reset();
  useHistoryStore.setState({
    anchor: null,
    timeline: HistoryTimeline.HistoryTimelineFresh,
    windowId: "15m",
    min: null,
    available: null,
    drag: { held: false },
    lanes: null,
    openDetectors: [],
    lanesError: null,
  });
});

const metric = (id: number, value: bigint) => ({ id, val: { case: "uint64" as const, value } });

// the live recorder.service, its storage metrics and whether it is stopped
function recorderPublishes(paused: boolean) {
  const recorder = create(EntitySchema, {
    id: RECORDER_SERVICE,
    metric: { metrics: [metric(1, 3_000n), metric(2, 70_000n), metric(5, paused ? 1n : 0n)] },
  });

  useEntityStore.setState({ entities: new Map([[RECORDER_SERVICE, recorder]]) });
}

afterEach(() => useHistoryStore.getState().goLive());

describe("history store", () => {
  it("stays live when history is unavailable", async () => {
    snapshot.mockRejectedValue(new Error("history recording is disabled on this node"));
    useHistoryStore.getState().seek(Date.now() - 60_000);
    await flush();
    expect(useHistoryStore.getState().anchor).toBeNull();
    expect(useEntityStore.getState().historyAt).toBeNull();
    expect(useHistoryStore.getState().error).toMatch(/disabled/);
  });

  it("stays live on the live world when nothing is recorded", async () => {
    useEntityStore.setState({
      entities: new Map([["live-1", create(EntitySchema, { id: "live-1" })]]),
    });
    snapshot.mockResolvedValue({ entities: [], live: false });
    useHistoryStore.getState().seek(Date.now() - 60_000);
    await flush();
    await nextFrame();
    expect(useHistoryStore.getState().anchor).toBeNull();
    expect(useEntityStore.getState().historyAt).toBeNull();
    expect([...useEntityStore.getState().entities.keys()]).toEqual(["live-1"]);
  });

  it("shows a snapshot on seek and the live world on goLive", async () => {
    const at = Date.now() - 60_000;
    snapshot.mockResolvedValue({
      entities: [create(EntitySchema, { id: "old" })],
      at: timestampFromMs(at),
    });
    useHistoryStore.getState().seek(at);
    await flush();
    await nextFrame();
    expect(useEntityStore.getState().historyAt).toBe(at);
    expect([...useEntityStore.getState().entities.keys()]).toEqual(["old"]);

    useHistoryStore.getState().goLive();
    expect(useHistoryStore.getState().anchor).toBeNull();
    expect(useEntityStore.getState().historyAt).toBeNull();
  });

  it("holds the timeline still under a drag and catches up after", async () => {
    snapshot.mockResolvedValue({ entities: [], at: timestampFromMs(Date.now()) });
    useHistoryStore.setState({ start: 1_000, end: 2_000 });
    useHistoryStore.getState().setDragging(true);
    // the poll, and a seek far outside the window, while dragging
    await useHistoryStore.getState().refresh();
    useHistoryStore.getState().seek(Date.now() - 3 * 60 * 60_000);
    await flush();
    expect(histogram).not.toHaveBeenCalled();
    expect(useHistoryStore.getState().start).toBe(1_000);
    expect(useHistoryStore.getState().end).toBe(2_000);

    useHistoryStore.getState().setDragging(false);
    await flush();
    expect(histogram).toHaveBeenCalled();
    expect(useHistoryStore.getState().end).toBeGreaterThan(2_000);
  });

  it("keeps a refresh answered under a drag for after it", async () => {
    let answer!: (v: unknown) => void;
    histogram.mockReturnValueOnce(new Promise((r) => (answer = r)));
    useHistoryStore.setState({ start: 1_000, end: 2_000 });
    const pending = useHistoryStore.getState().refresh();
    await flush();
    useHistoryStore.getState().setDragging(true);
    answer({ bucketMs: 3_000, buckets: [], events: [] });
    await pending;
    expect(useHistoryStore.getState().end).toBe(2_000);

    useHistoryStore.getState().setDragging(false);
    await flush();
    expect(useHistoryStore.getState().end).toBeGreaterThan(2_000);
  });

  it("moves the timeline to a cursor older than the window", async () => {
    const at = Date.now() - 3 * 60 * 60_000; // 3h back, window 15m
    snapshot.mockResolvedValue({ entities: [], at: timestampFromMs(at) });
    useHistoryStore.setState({ min: at - 60_000 });
    useHistoryStore.getState().seek(at);
    await flush();
    const req = histogram.mock.calls.at(-1)![0] as { until: Timestamp };
    const to = timestampMs(req.until);
    expect(to).toBeGreaterThan(at);
    expect(to).toBeLessThan(at + 15 * 60_000);
    expect(useHistoryStore.getState().end).toBe(to);
  });

  it("stops or resumes recording as the recorder's metric says it is, not as last pressed", async () => {
    recorderPublishes(true);
    await useHistoryStore.getState().toggleRecording();
    expect(runTask).toHaveBeenLastCalledWith({ entityId: "recorder.resume" });

    // pressed again before the metric changed: the recorder is still stopped
    await useHistoryStore.getState().toggleRecording();
    expect(runTask).toHaveBeenLastCalledWith({ entityId: "recorder.resume" });

    recorderPublishes(false);
    await useHistoryStore.getState().toggleRecording();
    expect(runTask).toHaveBeenLastCalledWith({ entityId: "recorder.stop" });
  });

  it("counts a bucket's changes by affiliation as the map colours them", async () => {
    const from = timestampFromMs(Date.now() - 60_000);

    histogram.mockResolvedValue({
      bucketMs: 10_000,
      events: [],
      buckets: [
        {
          from,
          changes: 40,
          late: 3,
          affiliation: { hostile: 1, suspect: 2, pending: 3, unknown: 5, friend: 7, neutral: 0 },
        },
        // a file recorded before the engine counted affiliations
        { from: timestampFromMs(Date.now() - 50_000), changes: 9, late: 0 },
      ],
    });

    await useHistoryStore.getState().refresh();

    expect(useHistoryStore.getState().bars.map((bar) => bar.affiliations)).toEqual([
      { Red: 3, Unknown: 8, Blue: 7 },
      {},
    ]);
  });

  it("reads the whole recording's histogram only while the overview is shown", async () => {
    const recordedFrom = Date.now() - 3 * 60 * 60_000;

    range.mockResolvedValue({ min: timestampFromMs(recordedFrom) });
    useHistoryStore.setState({ min: recordedFrom });

    const overviewRequests = () =>
      histogram.mock.calls.filter(([request]) => timestampMs(request.from) === recordedFrom);

    onTestFinished(useHistoryStore.getState().show("timeline"));
    await flush();

    expect(overviewRequests(), "collapsed: the window's histogram alone").toEqual([]);
    expect(histogram).toHaveBeenCalled();

    onTestFinished(useHistoryStore.getState().show("overview"));
    await flush();

    expect(overviewRequests()).toHaveLength(1);
  });

  it("reads every history call on the timeline the sync switch chose, fresh by default", async () => {
    const fresh = HistoryTimeline.HistoryTimelineFresh;
    const accepted = HistoryTimeline.HistoryTimelineAccepted;

    const timelines = () =>
      [snapshot, range, histogram, lanes].map((call) => call.mock.calls.at(-1)?.[0].timeline);

    snapshot.mockResolvedValue({ entities: [], at: timestampFromMs(Date.now() - 60_000) });
    lanes.mockResolvedValue({ lanes: [], nextPageToken: "" });
    onTestFinished(useHistoryStore.getState().show("rows"));
    useHistoryStore.getState().seek(Date.now() - 60_000);
    await useHistoryStore.getState().refresh();
    await flush();
    expect(timelines()).toEqual([fresh, fresh, fresh, fresh]);

    useHistoryStore.getState().setTimeline(accepted);
    await flush();
    expect(timelines()).toEqual([accepted, accepted, accepted, accepted]);
  });
});

describe("the timeline's rows", () => {
  const NOW = Date.UTC(2026, 10, 16, 15, 4, 37);
  const ts = (msAgo: number) => timestampFromMs(NOW - msAgo);
  const HOSTILE = ClassificationIdentity.ClassificationIdentityHostile;
  const SUSPECT = ClassificationIdentity.ClassificationIdentitySuspect;
  const FRIEND = ClassificationIdentity.ClassificationIdentityFriend;

  const lane = (
    entityId: string,
    label: string,
    aliveAgo: [number, number],
    currentAgo: number,
    identity = ClassificationIdentity.ClassificationIdentityInvalid,
  ) => ({
    entityId,
    label,
    identity,
    alive: [{ from: ts(aliveAgo[0]), until: ts(aliveAgo[1]) }],
    current: [{ from: ts(aliveAgo[0]), until: ts(currentAgo) }],
    detectorId: "",
    taxonomy: "",
    children: [],
  });

  const detectorLane = (
    id: string,
    label: string,
    aliveAgo: [number, number],
    taxonomies: { taxonomy: string; identity: ClassificationIdentity; entities: object[] }[],
    expanded: boolean,
  ) => ({
    ...lane(id, label, aliveAgo, aliveAgo[1], taxonomies[0]!.identity),
    children: taxonomies.map(({ taxonomy, identity, entities }) => ({
      ...lane("", "", aliveAgo, aliveAgo[1], identity),
      detectorId: id,
      taxonomy,
      children: expanded ? entities : [],
    })),
  });

  let stopShowingRows = () => {};

  beforeEach(() => {
    vi.useFakeTimers({ now: NOW, toFake: ["Date"] });

    lanes.mockResolvedValue({
      lanes: [
        lane("det-a", "Drone 4", [700_000, 530_000], 610_000, SUSPECT),
        lane("det-b", "Drone 7", [310_000, 120_000], 190_000, HOSTILE),
      ],
      nextPageToken: "next",
    });

    stopShowingRows = useHistoryStore.getState().show("rows");
  });

  afterEach(() => {
    stopShowingRows();
    vi.useRealTimers();
  });

  const forRows = (request: { filter?: object }) => request.filter === LANE_FILTER;

  it("draws a row for each lane the engine sends, in its order, and whether it left some out", async () => {
    range.mockResolvedValue({ min: timestampFromMs(NOW - 3 * 60 * 60_000) });
    useHistoryStore.setState({ min: NOW - 3 * 60 * 60_000 });

    lanes.mockImplementation(async (request: { filter?: object }) =>
      forRows(request)
        ? {
            // the engine's order, latest alive first, though Drone 4 appeared before rad-2
            lanes: [
              lane("det-a", "Drone 4", [2_100_000, 900_000], 1_900_000, SUSPECT),
              lane("rad-2", "rad-2", [1_800_000, 1_500_000], 1_600_000),
            ],
            nextPageToken: "next",
            total: 7,
          }
        : { lanes: [], nextPageToken: "" },
    );

    useHistoryStore.getState().setRange({ from: NOW - 43 * 60_000, to: NOW - 11 * 60_000 });
    await nextFrame();
    await flush();

    const asked = lanes.mock.calls.filter(([request]) => forRows(request)).at(-1)?.[0];

    expect([timestampMs(asked.from), timestampMs(asked.until)], "the window's own edges").toEqual([
      NOW - 43 * 60_000,
      NOW - 11 * 60_000,
    ]);
    expect(asked.limit, "no more rows than the timeline draws").toBe(500);
    expect(
      [asked.byDetector, asked.expand ?? [], asked.keep],
      "grouped by detector, no detector's entities, none selected",
    ).toEqual([true, [], []]);

    const rows = useHistoryStore.getState().lanes;

    expect(rows?.rows.map((r) => [r.kind, r.id, r.identity, r.alive[0]![0]])).toEqual([
      ["entity", "det-a", SUSPECT, NOW - 2_100_000],
      ["entity", "rad-2", ClassificationIdentity.ClassificationIdentityInvalid, NOW - 1_800_000],
    ]);

    expect(rows?.capped, "how many the engine sent of how many there are").toEqual({
      sent: 2,
      total: 7,
    });

    useHistoryStore.getState().setRange({ from: NOW - 97 * 60_000, to: NOW - 67 * 60_000 });
    await nextFrame();
    await flush();

    const reloaded = lanes.mock.calls.filter(([request]) => forRows(request)).at(-1)?.[0];

    expect(timestampMs(reloaded.from), "reloaded for the window moved to").toBe(NOW - 97 * 60_000);
  });

  it("asks once for a window moved into the past, though its bars differ from the window before", async () => {
    range.mockResolvedValue({ min: timestampFromMs(NOW - 3 * 60 * 60_000) });
    useHistoryStore.setState({
      min: NOW - 3 * 60 * 60_000,
      bars: [{ t: NOW - 4 * 60_000, changes: 2, late: 0, affiliations: {} }],
    });
    histogram.mockImplementation(
      () =>
        new Promise((resolve) =>
          setTimeout(
            () =>
              resolve({
                bucketMs: 10_000,
                buckets: [{ from: timestampFromMs(NOW - 40 * 60_000), changes: 7, late: 0 }],
                events: [],
              }),
            30,
          ),
        ),
    );
    lanes.mockClear();

    useHistoryStore.getState().setRange({ from: NOW - 43 * 60_000, to: NOW - 11 * 60_000 });
    await nextFrame();
    await new Promise((resolve) => setTimeout(resolve, 60));
    await flush();

    const asked = lanes.mock.calls
      .filter(([request]) => forRows(request))
      .map(([request]) => timestampMs(request.from));

    expect(asked).toEqual([NOW - 43 * 60_000]);
  });

  it("asks for no rows while none are shown, and for them once they are", async () => {
    stopShowingRows();
    stopShowingRows = () => {};
    lanes.mockClear();
    useHistoryStore.getState().setRange({ from: NOW - 43 * 60_000, to: NOW - 11 * 60_000 });
    await nextFrame();
    await flush();

    const rowRequests = () => lanes.mock.calls.filter(([request]) => forRows(request));

    expect(rowRequests()).toEqual([]);

    stopShowingRows = useHistoryStore.getState().show("rows");
    await flush();

    expect(rowRequests()).toHaveLength(1);
  });

  it("asks the engine to keep the selection's lane, and asks again when the selection changes", async () => {
    onTestFinished(() => useSelectionStore.getState().select(null));

    const asked = () => lanes.mock.calls.filter(([r]) => forRows(r)).at(-1)?.[0];

    useSelectionStore.getState().select("det-b");
    await flush();

    expect([asked().keep, asked().expand ?? []]).toEqual([["det-b"], []]);

    useSelectionStore.getState().select("trk-4");
    await flush();

    expect(asked().keep).toEqual(["trk-4"]);
  });

  // a camera's lane for the 10 s around a press on its taxonomy row, holding these detections
  const pickAnswer = (detector: string, entities: object[]) => ({
    lanes: [
      detectorLane(
        detector,
        detector,
        [605_000, 595_000],
        [{ taxonomy: "", identity: HOSTILE, entities }],
        true,
      ),
    ],
    nextPageToken: "",
  });

  it("selects the newest detection alive where a taxonomy row was pressed, asking for its camera only", async () => {
    onTestFinished(() => useSelectionStore.getState().select(null));

    const AT = NOW - 600_000;
    const seen = (msAgo: number) => ({ firstSeen: ts(msAgo) });
    // clipped to the 10 s alike, so only first seen tells the two alive at AT apart
    const older = { ...lane("det-old", "Old", [605_000, 595_000], 595_000), ...seen(900_000) };
    const newer = { ...lane("det-new", "New", [605_000, 595_000], 595_000), ...seen(700_000) };
    const notYet = { ...lane("det-later", "Later", [598_000, 595_000], 595_000), ...seen(598_000) };

    lanes.mockImplementation(async (request: { filter?: object }) =>
      forRows(request)
        ? { lanes: [], nextPageToken: "" }
        : pickAnswer("cam-3", [older, newer, notYet]),
    );

    useHistoryStore.getState().selectNewestIn({ detectorId: "cam-3", taxonomy: "", at: AT });
    await flush();

    const asked = lanes.mock.calls.filter(([r]) => !forRows(r)).at(-1)?.[0];

    expect([timestampMs(asked.from), timestampMs(asked.until)]).toEqual([AT - 5_000, AT + 5_000]);
    expect([asked.byDetector, asked.expand, asked.childrenLimit >= 1_000, asked.filter]).toEqual([
      true,
      ["cam-3"],
      true,
      { or: [{ detection: { detector: "cam-3" } }, { track: { tracker: "cam-3" } }] },
    ]);
    expect(useSelectionStore.getState().selectedEntityId).toBe("det-new");
  });

  it("selects nothing for a press on a taxonomy row once a newer press or a selection came", async () => {
    onTestFinished(() => useSelectionStore.getState().select(null));

    const AT = NOW - 600_000;
    const answers = new Map<string, () => void>();

    lanes.mockImplementation(
      (request: { filter?: object; expand?: string[] }) =>
        new Promise((resolve) => {
          if (forRows(request)) return resolve({ lanes: [], nextPageToken: "" });

          const camera = request.expand![0]!;
          const detection = lane(`det-of-${camera}`, "Drone", [605_000, 595_000], 595_000);

          answers.set(camera, () => resolve(pickAnswer(camera, [detection])));
        }),
    );

    const pick = (camera: string) =>
      useHistoryStore.getState().selectNewestIn({ detectorId: camera, taxonomy: "", at: AT });

    pick("cam-1");
    pick("cam-2");
    await flush();
    answers.get("cam-2")!();
    answers.get("cam-1")!();
    await flush();

    expect(useSelectionStore.getState().selectedEntityId, "the newer press").toBe("det-of-cam-2");

    pick("cam-3");
    await flush();
    useSelectionStore.getState().select("trk-x");
    answers.get("cam-3")!();
    await flush();

    expect(useSelectionStore.getState().selectedEntityId, "the operator's own pick").toBe("trk-x");
  });

  it("asks nothing new when the selection goes to none, or back to the one last kept", async () => {
    onTestFinished(() => useSelectionStore.getState().select(null));

    const rowRequests = () => lanes.mock.calls.filter(([r]) => forRows(r)).length;

    useSelectionStore.getState().select("boat-9");
    await flush();
    const asked = rowRequests();

    useSelectionStore.getState().select(null);
    await flush();

    expect(rowRequests(), "no selection to keep").toBe(asked);

    useSelectionStore.getState().select("boat-9");
    await flush();

    expect(rowRequests(), "the last answer kept it").toBe(asked);
  });

  it("asks again for a selection that comes back while the answer for another is on its way", async () => {
    onTestFinished(() => useSelectionStore.getState().select(null));

    const answers: (() => void)[] = [];
    const answerAll = async () => {
      for (const answer of answers.splice(0)) answer();
      await flush();
    };

    lanes.mockImplementation(
      (request: { filter?: object }) =>
        new Promise((resolve) => {
          const empty = { lanes: [], nextPageToken: "" };

          if (forRows(request)) answers.push(() => resolve(empty));
          else resolve(empty);
        }),
    );

    useSelectionStore.getState().select("trk-a");
    await flush();
    await answerAll();

    useSelectionStore.getState().select("trk-b");
    await flush();
    useSelectionStore.getState().select("trk-a");
    await flush();
    await answerAll();

    const asked = lanes.mock.calls.filter(([r]) => forRows(r)).at(-1)?.[0];

    expect(asked.keep).toEqual(["trk-a"]);
  });

  it("draws what a detector produced as one row, and opens it without asking again", async () => {
    lanes.mockImplementation(async () => ({
      lanes: [
        detectorLane(
          "cam-north",
          "Camera North",
          [300_000, 60_000],
          [
            { taxonomy: "vehicle.air", identity: HOSTILE, entities: [] },
            { taxonomy: "", identity: FRIEND, entities: [] },
          ],
          false,
        ),
        lane("radar-2", "Radar 2", [200_000, 100_000], 150_000),
      ],
      nextPageToken: "",
    }));

    useHistoryStore.getState().setWindow("1h");
    await flush();

    const row = (id: string) => useHistoryStore.getState().lanes!.rows.find((r) => r.id === id);
    const camera = row("cam-north");

    expect([camera?.kind, row("radar-2")?.kind]).toEqual(["detector", "entity"]);
    expect(camera?.label, "named as the engine names it").toBe("Camera North");

    expect(camera?.kind === "detector" && camera.taxonomies.map((t) => t.taxonomy)).toEqual([
      "vehicle.air",
      "",
    ]);
    expect(lanes.mock.calls.at(-1)?.[0].expand ?? [], "no detector's entities asked for").toEqual(
      [],
    );

    lanes.mockClear();
    useHistoryStore.getState().toggleDetector("cam-north");
    await flush();

    expect(useHistoryStore.getState().openDetectors, "open at once").toEqual(["cam-north"]);
    expect(lanes, "its taxonomies came already").not.toHaveBeenCalled();

    useHistoryStore.getState().toggleDetector("cam-north");

    expect(useHistoryStore.getState().openDetectors, "closed again").toEqual([]);
  });

  it("keeps the lanes and says why when they fail to load again", async () => {
    await flush();
    const { lanes: rows } = useHistoryStore.getState();
    lanes.mockRejectedValue(new Error("[unavailable] history service restarting"));
    useHistoryStore.getState().setWindow("1h");
    await flush();

    expect(useHistoryStore.getState().lanes).toBe(rows);
    expect(useHistoryStore.getState().lanesError).toBe("[unavailable] history service restarting");

    lanes.mockResolvedValue({ lanes: [], nextPageToken: "" });
    useHistoryStore.getState().setWindow("6h");
    await flush();

    expect(useHistoryStore.getState().lanesError, "loaded again").toBeNull();
  });

  it("loads the lanes of the newest range without waiting for a slow load of the one before", async () => {
    range.mockResolvedValue({ min: timestampFromMs(NOW - 3 * 60 * 60_000) });
    useHistoryStore.setState({ min: NOW - 3 * 60 * 60_000 });
    await flush();

    // the load for the first range answers only once it is given up
    const slow = (_request: HistoryLanesRequest, { signal }: { signal: AbortSignal }) =>
      new Promise((_, reject) => signal.addEventListener("abort", () => reject(signal.reason)));

    lanes.mockImplementationOnce(slow).mockImplementationOnce(slow);
    useHistoryStore.getState().setRange({ from: NOW - 140 * 60_000, to: NOW - 110 * 60_000 });
    await nextFrame();
    await flush();
    useHistoryStore.getState().setRange({ from: NOW - 97 * 60_000, to: NOW - 67 * 60_000 });
    await nextFrame();
    await nextFrame();
    await flush();

    const asked = lanes.mock.calls.map(
      ([req]: HistoryLanesRequest[]) => req?.from && timestampMs(req.from),
    );

    expect(asked, "the newest range").toContain(NOW - 97 * 60_000);
  });
});

describe("playing through the engine's replay", () => {
  const NOW = Date.UTC(2026, 10, 17, 9, 12, 5);
  const FROM = NOW - 9 * 60_000;

  type Response = {
    at: Timestamp;
    entities?: Entity[];
    changes?: unknown[];
    live?: boolean;
    capped?: boolean;
  };

  // one replay stream, with what the test sends and the signal it was opened with
  function openedReplays() {
    const opened: {
      request: { at: Timestamp; speed: number };
      signal: AbortSignal;
      send: (r: Response) => void;
    }[] = [];

    replay.mockImplementation((request, { signal }: { signal: AbortSignal }) => {
      const queue: Response[] = [];
      let wake = () => {};

      opened.push({
        request,
        signal,
        send: (response) => {
          queue.push(response);
          wake();
        },
      });

      return (async function* () {
        while (!signal.aborted) {
          const next = queue.shift();

          if (next) yield next;
          else await new Promise<void>((resolve) => (wake = resolve));
        }
      })();
    });

    return opened;
  }

  const entity = (id: string, label: string) => create(EntitySchema, { id, label });

  const shown = () =>
    [...useEntityStore.getState().entities.values()].map((e) => `${e.id}:${e.label}`).sort();

  beforeEach(() => {
    vi.useFakeTimers({
      now: NOW,
      toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "performance"],
    });
    snapshot.mockImplementation(({ at }: { at: Timestamp }) =>
      Promise.resolve({ at, entities: [] }),
    );
  });

  afterEach(() => vi.useRealTimers());

  it("shows the world where it starts, then only what changed, with no snapshot while it plays", async () => {
    const opened = openedReplays();
    useHistoryStore.getState().seek(FROM);
    await vi.advanceTimersByTimeAsync(0);
    useHistoryStore.getState().setSpeed(10);
    useHistoryStore.getState().play();
    const asked = snapshot.mock.calls.length;

    expect(opened).toHaveLength(1);
    expect(timestampMs(opened[0]!.request.at)).toBe(FROM);
    expect(opened[0]!.request.speed).toBe(10);

    opened[0]!.send({
      at: timestampFromMs(FROM),
      entities: [entity("drone-4", "Drone 4"), entity("rad-2", "Rad 2")],
    });
    await vi.advanceTimersByTimeAsync(250);
    opened[0]!.send({
      at: timestampFromMs(FROM + 2_500),
      changes: [
        { t: EntityChange.EntityChangeUpdated, entity: entity("drone-4", "Drone 4 moved") },
        { t: EntityChange.EntityChangeExpired, entity: entity("rad-2", "Rad 2") },
      ],
    });
    await vi.advanceTimersByTimeAsync(1_000);

    expect(shown()).toEqual(["drone-4:Drone 4 moved"]);
    expect(useEntityStore.getState().historyAt).toBe(FROM + 2_500);
    expect(snapshot.mock.calls.length, "asked while playing").toBe(asked);
  });

  it("says the instant shown left entities out until one shown in full, or live", async () => {
    snapshot.mockImplementation(({ at }: { at: Timestamp }) =>
      Promise.resolve({ at, entities: [], capped: timestampMs(at) === FROM }),
    );

    useHistoryStore.getState().seek(FROM);
    await vi.advanceTimersByTimeAsync(0);
    expect(useHistoryStore.getState().snapshotCapped).toBe(true);

    useHistoryStore.getState().seek(FROM + 60_000);
    await vi.advanceTimersByTimeAsync(0);
    expect(useHistoryStore.getState().snapshotCapped).toBe(false);

    useHistoryStore.getState().seek(FROM);
    await vi.advanceTimersByTimeAsync(0);
    useHistoryStore.getState().goLive();
    expect(useHistoryStore.getState().snapshotCapped).toBe(false);
  });

  it("says a replay left entities out from its first answer on, as its changes leave that be", async () => {
    const opened = openedReplays();
    useHistoryStore.getState().seek(FROM);
    await vi.advanceTimersByTimeAsync(0);
    useHistoryStore.getState().play();

    opened[0]!.send({ at: timestampFromMs(FROM), entities: [], capped: true });
    await vi.advanceTimersByTimeAsync(250);
    opened[0]!.send({ at: timestampFromMs(FROM + 250), changes: [] });
    await vi.advanceTimersByTimeAsync(250);

    expect(useHistoryStore.getState().snapshotCapped).toBe(true);
  });

  it("goes live when the replay reaches the present", async () => {
    const opened = openedReplays();
    useHistoryStore.getState().seek(FROM);
    await vi.advanceTimersByTimeAsync(0);
    useHistoryStore.getState().play();
    opened[0]!.send({ at: timestampFromMs(NOW), entities: [], live: true });
    await vi.advanceTimersByTimeAsync(0);

    expect(useHistoryStore.getState().anchor).toBeNull();
    expect(opened[0]!.signal.aborted).toBe(true);
  });

  it("plays on in a new stream from an instant sought while playing", async () => {
    const opened = openedReplays();
    useHistoryStore.getState().seek(FROM);
    await vi.advanceTimersByTimeAsync(0);
    useHistoryStore.getState().play();
    useHistoryStore.getState().seek(FROM + 4 * 60_000);

    expect(opened).toHaveLength(2);
    expect(opened[0]!.signal.aborted).toBe(true);
    expect(timestampMs(opened[1]!.request.at)).toBe(FROM + 4 * 60_000);
  });

  it("stops playing where it was when the replay fails", async () => {
    useHistoryStore.getState().seek(FROM);
    await vi.advanceTimersByTimeAsync(0);
    useHistoryStore.getState().setSpeed(10);
    useHistoryStore.getState().play();
    await vi.advanceTimersByTimeAsync(1_000);

    expect(useHistoryStore.getState().anchor?.paused).toBe(true);
    expect(playhead(), "no further than the failed stream got").toBe(FROM);
  });
});

describe("the timeline's rules", () => {
  const NOW = Date.UTC(2026, 10, 16, 15, 4, 37);

  const marker = (t: number) => ({
    t,
    kind: HistoryEventKind.HistoryEventKindAlert,
    id: "rad-2",
    label: "Rad 2",
  });

  beforeEach(() => {
    vi.useFakeTimers({
      now: NOW,
      toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "performance"],
    });
    snapshot.mockImplementation(({ at }: { at: Timestamp }) =>
      Promise.resolve({ at, entities: [] }),
    );

    // playing opens a stream that stays open and sends nothing, so only the clock moves the playhead
    replay.mockImplementation((_request, { signal }: { signal: AbortSignal }) => ({
      [Symbol.asyncIterator]: () => ({
        next: () =>
          new Promise((resolve) =>
            signal.addEventListener("abort", () => resolve({ done: true, value: undefined })),
          ),
      }),
    }));
  });

  afterEach(() => vi.useRealTimers());

  // the engine's lanes, each alive from `from` minutes ago to `to` minutes ago (0 is now)
  const engineLanes = (spans: Record<string, [number, number]>) => ({
    nextPageToken: "",
    lanes: Object.entries(spans).map(([entityId, [from, to]]) => ({
      entityId,
      label: entityId,
      identity: ClassificationIdentity.ClassificationIdentityUnknown,
      alive: [
        { from: timestampFromMs(NOW - from * 60_000), until: timestampFromMs(NOW - to * 60_000) },
      ],
      current: [],
      children: [],
    })),
  });

  const shownIds = () => useHistoryStore.getState().lanes?.rows.map((row) => row.id);

  it("shows the loaded rows of a narrower window at once, in the order the engine sends them", async () => {
    lanes.mockResolvedValue({
      ...engineLanes({ "trk-b": [6, 0], "trk-z": [14, 0], "trk-c": [13, 2], "trk-a": [10, 8] }),
      nextPageToken: "next",
      total: 9,
    });
    useHistoryStore.setState({ windowId: "15m", range: null, min: NOW - 60 * 60_000 });
    onTestFinished(useHistoryStore.getState().show("rows"));
    await vi.advanceTimersByTimeAsync(0);

    expect(shownIds()).toEqual(["trk-b", "trk-z", "trk-c", "trk-a"]);

    // the engine has not answered for the narrower window yet
    lanes.mockImplementation(() => new Promise(() => {}));
    useHistoryStore.getState().setRange({ from: NOW - 7 * 60_000, to: NOW - 60_000 });
    await vi.advanceTimersByTimeAsync(0);

    expect(shownIds()).toEqual(["trk-b", "trk-z", "trk-c"]);
    expect(
      useHistoryStore.getState().lanes?.capped,
      "as the engine answered, not the rows still shown",
    ).toEqual({ sent: 4, total: 9 });
  });

  describe("a lane the answer cut where the asked span ends", () => {
    const lastEnds = (of: "alive" | "current" = "alive") =>
      Object.fromEntries(
        (useHistoryStore.getState().lanes?.rows ?? []).map((row) => [row.id, row[of].at(-1)?.[1]]),
      );

    it("goes on past now while following, until after the next answer, and an ended one does not", async () => {
      const sent = engineLanes({ "trk-on": [6, 0], "trk-gone": [11, 3] });
      const answeredAt: number[] = [];

      lanes.mockImplementation(
        () =>
          new Promise((resolve) =>
            setTimeout(() => {
              answeredAt.push(Date.now());
              resolve({
                ...sent,
                lanes: sent.lanes.map((lane) => ({
                  ...lane,
                  current: [{ from: timestampFromMs(NOW - 60_000), until: lane.alive[0]!.until }],
                })),
              });
            }, 300),
          ),
      );
      useHistoryStore.setState({ windowId: "15m", range: null, min: NOW - 60 * 60_000 });
      onTestFinished(useHistoryStore.getState().show("timeline"));
      onTestFinished(useHistoryStore.getState().show("rows"));
      await vi.advanceTimersByTimeAsync(300);

      const [alive, current] = [lastEnds()["trk-on"]!, lastEnds("current")["trk-on"]!];

      expect(lastEnds()["trk-gone"]).toBe(NOW - 3 * 60_000);

      await vi.advanceTimersByTimeAsync(5_000);

      expect(answeredAt.length, "answered again").toBeGreaterThan(1);
      expect(alive).toBeGreaterThan(answeredAt[1]!);
      expect(current).toBeGreaterThan(answeredAt[1]!);
    });

    it("ends where it was cut in a window of the past", async () => {
      lanes.mockResolvedValue(engineLanes({ "trk-on": [9, 4] }));
      useHistoryStore.setState({ windowId: "15m", range: null, min: NOW - 60 * 60_000 });
      useHistoryStore.getState().setRange({ from: NOW - 9 * 60_000, to: NOW - 4 * 60_000 });
      onTestFinished(useHistoryStore.getState().show("rows"));
      await vi.advanceTimersByTimeAsync(100);

      expect(useHistoryStore.getState().follows).toBe(false);
      expect(lastEnds()["trk-on"]).toBe(NOW - 4 * 60_000);
    });
  });

  it("reads a short window every second and a long one every 5 s, the recording every 5 s", async () => {
    const recordedFrom = NOW - 3 * 60 * 60_000;
    range.mockResolvedValue({ min: timestampFromMs(recordedFrom) });
    useHistoryStore.setState({ windowId: "1m", range: null, min: recordedFrom });
    onTestFinished(useHistoryStore.getState().show("timeline"));
    onTestFinished(useHistoryStore.getState().show("overview"));
    await vi.advanceTimersByTimeAsync(0);

    const spanning = (span: number) =>
      histogram.mock.calls.filter(
        ([r]) =>
          timestampMs(r.until) - timestampMs(r.from) === span &&
          timestampMs(r.from) !== recordedFrom,
      ).length;

    const recording = () =>
      histogram.mock.calls.filter(([r]) => timestampMs(r.from) === recordedFrom).length;

    histogram.mockClear();
    await vi.advanceTimersByTimeAsync(10_000);

    expect(spanning(60_000)).toBe(10);
    expect(recording()).toBe(2);

    useHistoryStore.getState().setWindow("1h");
    await vi.advanceTimersByTimeAsync(0);
    histogram.mockClear();
    await vi.advanceTimersByTimeAsync(10_000);

    expect(spanning(60 * 60_000)).toBe(2);
  });

  it("keeps following now while it plays from the window's start at 1×", async () => {
    useHistoryStore.setState({ windowId: "5m", range: null, speed: 1, min: NOW - 60 * 60_000 });
    onTestFinished(useHistoryStore.getState().show("timeline"));
    await vi.advanceTimersByTimeAsync(0);

    useHistoryStore.getState().togglePlay();
    // the playhead runs on the monotonic clock, the window on the wall clock, and they drift apart
    vi.setSystemTime(Date.now() + 5);
    await vi.advanceTimersByTimeAsync(5_000);

    const read = histogram.mock.calls.at(-1)![0] as { until: Timestamp };

    expect(useHistoryStore.getState().anchor?.paused, "playing").toBe(false);
    expect(useHistoryStore.getState().follows).toBe(true);
    expect(Date.now() - timestampMs(read.until)).toBeLessThan(1_500);
  });

  it("shows the bars of a window whose answer takes longer than a poll", async () => {
    histogram.mockImplementation(
      () =>
        new Promise((resolve) =>
          setTimeout(
            () =>
              resolve({
                bucketMs: 10_000,
                buckets: [{ from: timestampFromMs(NOW - 30_000), changes: 7, late: 0 }],
                events: [],
              }),
            1_500,
          ),
        ),
    );
    useHistoryStore.setState({ windowId: "1m", range: null, bars: [] });
    onTestFinished(useHistoryStore.getState().show("timeline"));
    await vi.advanceTimersByTimeAsync(4_000);

    expect(useHistoryStore.getState().bars.map((bar) => bar.changes)).toEqual([7]);
  });

  it("asks for artifacts with every recorded instant", async () => {
    useHistoryStore.getState().seek(NOW - 7 * 60_000);
    await vi.advanceTimersByTimeAsync(0);

    expect(snapshot).toHaveBeenCalledWith(
      expect.objectContaining({ filter: { or: expect.arrayContaining([{ component: [61] }]) } }),
      expect.anything(),
    );
  });

  it("stays live on a click within a second of now", async () => {
    useHistoryStore.getState().seek(NOW - 700);
    await vi.advanceTimersByTimeAsync(20);

    expect(useHistoryStore.getState().anchor).toBeNull();
    expect(snapshot).not.toHaveBeenCalled();
  });

  it("plays into live a second before now", async () => {
    useHistoryStore.setState({ speed: 10 });
    useHistoryStore.getState().seek(NOW - 10_000);
    useHistoryStore.getState().togglePlay();
    await vi.advanceTimersByTimeAsync(750);

    expect(playhead(), "0.75 s at 10×").toBe(NOW - 2_500);

    await vi.advanceTimersByTimeAsync(250);

    expect(useHistoryStore.getState().anchor).toBeNull();
  });

  describe("steps between the recording's events", () => {
    const recorded = (times: number[]) =>
      histogram.mockImplementation(async (req: { from: Timestamp; until: Timestamp }) => {
        // as the engine reads, from the start of the bucket holding `from` to before `until`
        const from = Math.floor(timestampMs(req.from) / 10_000) * 10_000;
        const until = timestampMs(req.until);

        return {
          bucketMs: 10_000,
          buckets: [],
          events: times
            .filter((t) => t >= from && t < until)
            .map((t) => ({ at: timestampFromMs(t), kind: 1, entityId: "trk-1", label: "Track 1" })),
        };
      });

    const step = async (from: number | null, dir: 1 | -1) => {
      if (from !== null) useHistoryStore.getState().seek(from);

      useHistoryStore.getState().stepEvent(dir);
      await vi.advanceTimersByTimeAsync(20);

      return useHistoryStore.getState().anchor?.recAt ?? "live";
    };

    it("forward from one event to the next, past the window's edge", async () => {
      recorded([NOW - 3 * 60_000 + 4_000, NOW - 2 * 60_000]);

      expect(await step(NOW - 3 * 60_000 + 4_000, 1)).toBe(NOW - 2 * 60_000);
    });

    it("forward into live after the last event", async () => {
      recorded([NOW - 9 * 60_000]);

      expect(await step(NOW - 3 * 60_000, 1)).toBe("live");
    });

    it("back from one event to the one before, however far", async () => {
      recorded([NOW - 3 * 60 * 60_000, NOW - 3 * 60_000 + 4_000]);

      expect(await step(NOW - 3 * 60_000 + 4_000, -1)).toBe(NOW - 3 * 60 * 60_000);
    });

    it("back from live from a second before now", async () => {
      recorded([NOW - 6 * 60_000, NOW - 400]);

      expect(await step(null, -1)).toBe(NOW - 6 * 60_000);
    });

    it("past the other events of the same second", async () => {
      recorded([NOW - 3 * 60_000, NOW - 3 * 60_000 + 300, NOW - 3 * 60_000 + 700, NOW - 60_000]);

      expect(await step(NOW - 3 * 60_000, 1)).toBe(NOW - 60_000);
    });

    it("to an event a long window's thinned markers left out", async () => {
      recorded([NOW - 9 * 60_000, NOW - 7 * 60_000, NOW - 5 * 60_000]);
      useHistoryStore.setState({ markers: [marker(NOW - 9 * 60_000), marker(NOW - 5 * 60_000)] });

      expect(await step(NOW - 9 * 60_000, 1)).toBe(NOW - 7 * 60_000);
    });

    it("leaving a seek made while the step waits where it is", async () => {
      let answer!: (v: unknown) => void;
      useHistoryStore.getState().seek(NOW - 3 * 60_000);
      histogram.mockReturnValueOnce(new Promise((r) => (answer = r)));
      useHistoryStore.getState().stepEvent(1);
      useHistoryStore.getState().seek(NOW - 4 * 60_000);
      answer({ bucketMs: 10_000, buckets: [], events: [{ at: timestampFromMs(NOW - 60_000) }] });
      await vi.advanceTimersByTimeAsync(0);

      expect(useHistoryStore.getState().anchor?.recAt).toBe(NOW - 4 * 60_000);
    });
  });

  it("spans everything recorded, and at least 15 minutes, in the all window", async () => {
    range.mockResolvedValue({ min: timestampFromMs(NOW - 6 * 60_000) });
    useHistoryStore.getState().setWindow("all");
    await vi.advanceTimersByTimeAsync(0);

    expect([useHistoryStore.getState().start, useHistoryStore.getState().end]).toEqual([
      NOW - 15 * 60_000,
      NOW,
    ]);

    range.mockResolvedValue({ min: timestampFromMs(NOW - 3 * 60 * 60_000) });
    await useHistoryStore.getState().refresh();

    expect(useHistoryStore.getState().start).toBe(NOW - 3 * 60 * 60_000);
  });

  describe("gives up an instant the history does not answer", () => {
    const shown = NOW - 31 * 60_000;
    const unanswered = NOW - 24 * 60_000 - 417;
    const newest = NOW - 22 * 60_000 - 903;

    const hangs = createClient(
      HistoryService,
      createRouterTransport(({ service }) =>
        service(HistoryService, {
          replay: () => ({
            [Symbol.asyncIterator]: () => ({ next: () => new Promise(() => {}) }),
          }),
        }),
      ),
    );

    const failures = () => {
      const failed: number[] = [];

      onTestFinished(
        useHistoryStore.subscribe(({ seekError }) => {
          if (seekError) failed.push(seekError.at);
        }),
      );

      return failed;
    };

    const nextSnapshotHangs = () =>
      snapshot.mockImplementationOnce(async (req, options) => {
        for await (const res of hangs.replay(req, options)) return res;
      });

    it("says so, with the line on the instant still shown", async () => {
      useHistoryStore.getState().seek(shown);
      await vi.advanceTimersByTimeAsync(0);

      nextSnapshotHangs();
      const failed = failures();
      useHistoryStore.getState().seek(unanswered);
      await vi.advanceTimersByTimeAsync(20_000);

      expect(failed, "said once it was given up").toEqual([unanswered]);
      expect(lineAt()).toBe(shown);

      useHistoryStore.getState().seek(newest);
      await vi.advanceTimersByTimeAsync(20);

      expect(useEntityStore.getState().historyAt).toBe(newest);
    });

    it("that a drag passed, then asks for where the drag is, saying nothing", async () => {
      useHistoryStore.getState().seek(shown);
      await vi.advanceTimersByTimeAsync(0);

      nextSnapshotHangs();
      const failed = failures();
      useHistoryStore.getState().setDragging(true);
      useHistoryStore.getState().seek(unanswered);
      useHistoryStore.getState().seek(newest);
      await vi.advanceTimersByTimeAsync(20_000);

      expect(failed).toEqual([]);
      expect(timestampMs(snapshot.mock.lastCall![0].at), "asked next").toBe(newest);
      expect(useEntityStore.getState().historyAt, "the newest is shown").toBe(newest);
    });
  });

  describe("the line", () => {
    const engineAnswers = () => {
      const open = new Map<number, { answer: (served: number) => void; fail: () => void }>();
      const cancelled: number[] = [];

      snapshot.mockImplementation(
        ({ at }: { at: Timestamp }, { signal }: { signal: AbortSignal }) =>
          new Promise((resolve, reject) => {
            const t = timestampMs(at);

            open.set(t, {
              answer: (served) => resolve({ at: timestampFromMs(served), entities: [] }),
              fail: () => reject(new Error("deadline exceeded")),
            });

            signal.addEventListener("abort", () => {
              cancelled.push(t);
              reject(new Error("canceled"));
            });
          }),
      );

      return {
        asked: () => snapshot.mock.calls.map(([request]) => timestampMs(request.at)),
        cancelled,
        answer: async (asked: number, served = asked) => {
          open.get(asked)!.answer(served);
          await vi.advanceTimersByTimeAsync(20);
        },
        fail: async (asked: number) => {
          open.get(asked)!.fail();
          await vi.advanceTimersByTimeAsync(20);
        },
      };
    };

    const seek = (at: number) => useHistoryStore.getState().seek(at);

    const A = NOW - 9 * 60_000 - 137;
    const B = NOW - 6 * 60_000 - 911;
    const C = NOW - 4 * 60_000 - 23;

    it("stays on the last of quick clicks, and the map goes straight there", async () => {
      const engine = engineAnswers();
      const shown = NOW - 12 * 60_000 - 501;
      seek(shown);
      await engine.answer(shown);

      const marked: (number | null)[] = [];
      const mark = () => void marked.push(lineAt());
      onTestFinished(useHistoryStore.subscribe(mark));
      onTestFinished(useEntityStore.subscribe(mark));

      seek(A);
      seek(B);
      seek(C);
      await vi.advanceTimersByTimeAsync(0);

      expect(lineAt()).toBe(C);
      expect(engine.cancelled).toEqual([A]);
      expect(engine.asked(), "the click in between is never asked for").toEqual([shown, A, C]);

      await engine.answer(A);

      expect(lineAt(), "an older answer").toBe(C);
      expect(useEntityStore.getState().historyAt).toBe(shown);

      await engine.answer(C);

      expect(useEntityStore.getState().historyAt).toBe(C);
      expect(lineAt()).toBe(C);
      expect(
        marked.slice(marked.indexOf(C)),
        "the line never returns to the old instant after the last click",
      ).not.toContain(shown);
    });

    it("stays off live when a second click from live cancels the first", async () => {
      const engine = engineAnswers();
      seek(A);
      seek(B);
      await vi.advanceTimersByTimeAsync(0);

      expect(engine.cancelled).toEqual([A]);
      expect(useHistoryStore.getState().anchor?.recAt).toBe(B);
      expect(useHistoryStore.getState().seekError).toBeNull();
    });

    it("holds where a drag let go until that instant is shown, then marks the one shown", async () => {
      const engine = engineAnswers();
      seek(A);
      await engine.answer(A);
      useHistoryStore.getState().setDragging(true);
      seek(B);
      seek(C);
      useHistoryStore.getState().setDragging(false);

      await engine.answer(B);

      expect(useEntityStore.getState().historyAt, "the map shows an instant the drag passed").toBe(
        B,
      );
      expect(lineAt()).toBe(C);
      expect(engine.asked()).toEqual([A, B, C]);

      const served = C - 4_311;
      await engine.answer(C, served);

      expect(lineAt()).toBe(served);
    });

    it("says nothing of a drag's seek that failed after a newer one", async () => {
      const engine = engineAnswers();
      seek(A);
      await engine.answer(A);
      useHistoryStore.getState().setDragging(true);
      seek(B);
      seek(C);
      useHistoryStore.getState().setDragging(false);

      await engine.fail(B);

      expect(useHistoryStore.getState().seekError).toBeNull();
      expect(lineAt()).toBe(C);

      await engine.fail(C);

      expect(useHistoryStore.getState().seekError?.at).toBe(C);
      expect(lineAt(), "the line returns to the instant the map shows").toBe(A);
    });

    it("says nothing of the seek that going live cancelled", async () => {
      const engine = engineAnswers();
      seek(A);
      useHistoryStore.getState().goLive();
      await vi.advanceTimersByTimeAsync(20);

      expect(engine.cancelled).toEqual([A]);
      expect(useHistoryStore.getState().error).toBeNull();
      expect(lineAt()).toBeNull();
    });

    it("follows the map once playing shows its first instant", async () => {
      const served = B + 3_471;
      engineAnswers();
      replay.mockImplementation((_request, { signal }: { signal: AbortSignal }) => ({
        async *[Symbol.asyncIterator]() {
          yield { at: timestampFromMs(served), entities: [] };
          await new Promise((resolve) => signal.addEventListener("abort", resolve));
        },
      }));

      seek(B);
      useHistoryStore.getState().togglePlay();
      await vi.advanceTimersByTimeAsync(20);

      expect(useEntityStore.getState().historyAt).toBe(served);
      expect(lineAt()).toBe(served);
    });
  });

  it("stops playing when the last timeline closes", async () => {
    const closeFirst = useHistoryStore.getState().show("timeline");
    const closeSecond = useHistoryStore.getState().show("timeline");
    useHistoryStore.getState().seek(NOW - 10 * 60_000);
    useHistoryStore.getState().togglePlay();
    closeFirst();
    await vi.advanceTimersByTimeAsync(1_300);

    expect(useHistoryStore.getState().anchor?.paused, "another timeline still shows it").toBe(
      false,
    );

    closeSecond();
    const stoppedAt = playhead();
    await vi.advanceTimersByTimeAsync(1_000);

    expect(useHistoryStore.getState().anchor?.paused).toBe(true);
    expect(playhead(), "stopped where it was").toBe(stoppedAt);
  });
});
