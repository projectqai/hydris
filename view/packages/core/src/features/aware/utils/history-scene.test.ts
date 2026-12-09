import { HistoryEventKind } from "@projectqai/proto/history";
import { ClassificationIdentity } from "@projectqai/proto/world";
import { describe, expect, it } from "vitest";

import type { TrackStatus } from "../../../lib/api/use-track-utils";
import type { HistoryBar, HistoryMarker } from "../store/history-store";
import type { LaneEntity, LaneRow } from "./history-lanes";
import {
  histogramContent,
  legendKey,
  markerGlyphs,
  pickedSpans,
  pressTarget,
  ROW_PX,
  rowLayers,
  type ShownRow,
  shownRows,
  stripBlocks,
  type TimelineLayer,
  type TimelineMark,
  timelineMessage,
  windowView,
} from "./history-scene";

const NOW = 1_763_296_123_456;

// 1 s per px on a 900 px track
const WINDOW = { from: NOW - 900_000, to: NOW };
const HEIGHT = 80;

const at = (px: number) => WINDOW.from + px * 1_000;

// current from start to end, alive a little past it, as the engine's Lanes sends it
const entity = (
  id: string,
  start: number,
  end: number,
  identity = ClassificationIdentity.ClassificationIdentityInvalid,
): LaneEntity => ({
  id,
  label: `${id} label`,
  identity,
  alive: [[start, end + 30_000]],
  current: [[start, end]],
});

const spansOf = (layers: TimelineLayer[], find: (layer: TimelineLayer) => boolean) =>
  layers.filter(find).flatMap((layer) => layer.spans);

const isMark = (mark: TimelineMark) => (layer: TimelineLayer) =>
  "mark" in layer.paint && layer.paint.mark === mark;

const isLook = (look: "current" | "alive" | "outline") => (layer: TimelineLayer) =>
  "row" in layer.paint && layer.paint.look === look;

const BARS: HistoryBar[] = [
  { t: at(100), changes: 10, late: 4, affiliations: { Blue: 1, Red: 2, Unknown: 2 } },
  { t: at(500), changes: 5, late: 0, affiliations: {} },
  { t: at(700), changes: 8, late: 2, affiliations: { Neutral: 2 } },
  { t: at(800), changes: 0, late: 0, affiliations: {} },
];

const isAffiliation = (status: TrackStatus) => (layer: TimelineLayer) =>
  "affiliation" in layer.paint && layer.paint.affiliation === status;

const tops = (layers: TimelineLayer[], find: (layer: TimelineLayer) => boolean) =>
  spansOf(layers, find).map((span) => [span.top, span.height]);

describe("the histogram", () => {
  const { layers } = histogramContent(
    { window: WINDOW, recordedFrom: WINDOW.from, markers: [], bars: BARS },
    10_000,
    HEIGHT,
  );

  it("stacks each bucket by its affiliation counts, hostile on top, the busiest filling the height", () => {
    // the bottom part gets the 4 px floor, then each change is 19 px
    expect(tops(layers, isAffiliation("Unknown"))).toEqual([[38, 42]]);
    expect(tops(layers, isAffiliation("Red"))).toEqual([[0, 38]]);
    expect(tops(layers, isAffiliation("Neutral"))).toEqual([[38, 42]]);
  });

  it("leaves friendly out of the stack", () => {
    expect(tops(layers, isAffiliation("Blue"))).toEqual([]);
  });

  it("draws the late changes as that share of the stack, from its top", () => {
    expect(tops(layers, isMark("lateChanges"))).toEqual([
      [0, 32],
      [38, 10.5],
    ]);
  });

  it("draws a low bar where something was recorded but nothing affiliated, nothing where nothing was", () => {
    expect(spansOf(layers, isMark("quiet")).map((span) => [span.from, span.top])).toEqual([
      [at(500), 78],
    ]);
  });
});

// On the accepted timeline the engine counts a late change where it arrived, and its affiliation
// where it happened.
const ACCEPTED_BARS: HistoryBar[] = [
  { t: at(100), changes: 2, late: 1, affiliations: {} },
  { t: at(300), changes: 0, late: 0, affiliations: { Red: 2 } },
  { t: at(500), changes: 4, late: 0, affiliations: { Blue: 4 } },
];

describe("the histogram with late changes", () => {
  const { layers } = histogramContent(
    { window: WINDOW, recordedFrom: WINDOW.from, markers: [], bars: ACCEPTED_BARS },
    10_000,
    HEIGHT,
  );

  it("marks the late share of a bucket with nothing affiliated, from the top of its low bar", () => {
    expect(
      spansOf(layers, isMark("lateChanges")).map((span) => [span.from, span.top, span.height]),
    ).toEqual([[at(100), 78, 1]]);
  });

  it("stacks the affiliations counted where the changes happened, though none arrived there", () => {
    expect(
      spansOf(layers, isAffiliation("Red")).map((span) => [span.from, span.top, span.height]),
    ).toEqual([[at(300), 0, 80]]);
  });

  it("draws nothing for a bucket where only friendly changed", () => {
    const drawn = layers.flatMap((layer) => layer.spans).filter((span) => span.from === at(500));

    expect(drawn).toEqual([]);
  });

  it("colours the strip where the changes happened, though none arrived there", () => {
    const red = stripBlocks(ACCEPTED_BARS, 10_000, 5).filter(isAffiliation("Red"));

    expect(red.map((layer) => layer.spans[0]!.from)).toEqual([at(300)]);
  });

  it("leaves the strip empty for a bucket where only friendly changed", () => {
    const blocks = stripBlocks(ACCEPTED_BARS, 10_000, 5);
    const drawn = blocks.filter((layer) => layer.spans[0]!.from === at(500));

    expect(drawn).toEqual([]);
  });
});

describe("the strip", () => {
  const blocks = stripBlocks(BARS, 10_000, 5);

  const look = (find: (layer: TimelineLayer) => boolean) =>
    blocks
      .filter(find)
      .map((layer) => [
        layer.spans[0]!.from,
        "affiliation" in layer.paint ? layer.paint.opacity : null,
      ]);

  it("colours each bucket by the most severe affiliation in it, more opaque the more were counted", () => {
    expect(look(isAffiliation("Red"))).toEqual([[at(100), 1]]);
    // two of the busiest bucket's four
    expect(look(isAffiliation("Neutral"))).toEqual([[at(700), 0.675]]);
    expect(look(isAffiliation("Blue"))).toEqual([]);
  });

  it("draws a faint block where something was recorded but nothing affiliated, none where nothing was", () => {
    expect(look(isMark("quiet"))).toEqual([[at(500), null]]);
  });
});

describe("a row", () => {
  const SEEN_TWICE: LaneEntity = {
    id: "det-r",
    label: "Drone 4",
    identity: ClassificationIdentity.ClassificationIdentityHostile,
    alive: [[at(100), at(640)]],
    current: [
      [at(212), at(340)],
      [at(377), at(561)],
    ],
  };

  const px = (spans: { from: number; to: number }[]) =>
    spans.map((span) => [(span.from - WINDOW.from) / 1_000, (span.to - WINDOW.from) / 1_000]);

  it("draws current solid over alive faded and outlined, in the entity's identity", () => {
    const layers = rowLayers(SEEN_TWICE, null);

    expect(px(spansOf(layers, isLook("current")))).toEqual([
      [212, 340],
      [377, 561],
    ]);

    expect(px(spansOf(layers, isLook("alive")))).toEqual([[100, 640]]);
    expect(px(spansOf(layers, isLook("outline")))).toEqual([[100, 640]]);

    const paints = layers.flatMap((layer) => ("row" in layer.paint ? [layer.paint.row] : []));

    expect(new Set(paints)).toEqual(new Set(["Red"]));
  });

  it("outlines where the selection was alive", () => {
    const picked = rowLayers(SEEN_TWICE, [[at(300), at(420)]]);

    expect(px(spansOf(picked, isMark("picked")))).toEqual([[300, 420]]);
    expect(spansOf(rowLayers(SEEN_TWICE, null), isMark("picked"))).toEqual([]);
  });
});

describe("the rows of detectors", () => {
  const HOSTILE = ClassificationIdentity.ClassificationIdentityHostile;
  const FRIEND = ClassificationIdentity.ClassificationIdentityFriend;

  const drone7 = entity("drone-7", at(120), at(180), HOSTILE);
  const drone9 = entity("drone-9", at(150), at(300), HOSTILE);
  const truck2 = entity("truck-2", at(400), at(470), FRIEND);

  const camera: LaneRow = {
    kind: "detector",
    id: "cam-north",
    label: "Camera North",
    identity: HOSTILE,
    alive: [[at(120), at(500)]],
    current: [[at(120), at(470)]],
    taxonomies: [
      {
        taxonomy: "vehicle.unmanned.air",
        identity: HOSTILE,
        alive: [[at(120), at(330)]],
        current: [[at(120), at(300)]],
        entities: [drone7, drone9],
      },
      {
        taxonomy: "vehicle.land",
        identity: FRIEND,
        alive: [[at(400), at(500)]],
        current: [[at(400), at(470)]],
        entities: [truck2],
      },
    ],
  };

  const radar: LaneRow = { kind: "entity", ...entity("radar-2", at(600), at(700)) };

  const LABEL_PX = 144;
  const spanTop = (i: number) => i * ROW_PX + rowLayers(radar, null)[0]!.spans[0]!.top;

  const press = (rows: ShownRow[], x: number, row: number) =>
    pressTarget(
      WINDOW,
      rows,
      { at: at(x), x: x + LABEL_PX, y: spanTop(row), msPerPx: 1_000, now: NOW },
      LABEL_PX,
      0,
    );

  it("selects the detector for a press on its row", () => {
    expect(press(shownRows([camera], []), 250, 0).rowId).toBe("cam-north");
  });

  it("asks which entity of a taxonomy row was newest at the instant pressed on it", () => {
    const rows = shownRows([camera], ["cam-north"]);
    const drones = press(rows, 160, 1);

    expect([drones.rowId, drones.pick]).toEqual([
      null,
      { detectorId: "cam-north", taxonomy: "vehicle.unmanned.air", at: at(160) },
    ]);
    expect(press(rows, 450, 2).pick?.taxonomy).toBe("vehicle.land");
  });

  it("marks the selected entity's spans on its taxonomy row, and nothing on the others", () => {
    const [detector, drones, land] = shownRows([camera], ["cam-north"]);

    expect(pickedSpans(drones!, "drone-9")).toBe(drone9.alive);
    expect(pickedSpans(land!, "drone-9")).toBeNull();
    expect(pickedSpans(detector!, "drone-9")).toBeNull();
    expect(pickedSpans(detector!, "cam-north")).toBe(camera.alive);
  });

  it("keys every row apart, even a track that shares its id with a detector", () => {
    const sameId: LaneRow = { kind: "entity", ...entity("cam-north", at(600), at(700)) };
    const keys = shownRows([sameId, camera], ["cam-north"]).map((row) => row.key);

    expect(new Set(keys).size).toBe(keys.length);
  });

  it("lists the colors the rows draw in the window, most severe first, without counts", () => {
    const NEUTRAL = ClassificationIdentity.ClassificationIdentityNeutral;
    const gone: LaneRow = { kind: "entity", ...entity("boat-4", at(-300), at(-200), NEUTRAL) };

    const rows = shownRows([radar, gone, camera], ["cam-north"]).map((row) => row.lane);

    expect(legendKey(WINDOW, rows)).toEqual(["Red", "Blue", "Unclassified"]);
  });
});

describe("markerGlyphs", () => {
  const marker = (t: number, kind: HistoryEventKind, affiliation?: TrackStatus): HistoryMarker => ({
    t,
    kind,
    id: `m-${t}`,
    label: "",
    affiliation,
  });

  const ranks = (markers: HistoryMarker[]) => markerGlyphs(markers).map((glyph) => glyph.rank);

  it("ranks a track marker higher the more severe its affiliation", () => {
    const [unknownNew, hostileNew, friendLost, plainNew] = ranks([
      marker(at(10), HistoryEventKind.HistoryEventKindTrackNew, "Unknown"),
      marker(at(12), HistoryEventKind.HistoryEventKindTrackNew, "Red"),
      marker(at(14), HistoryEventKind.HistoryEventKindTrackLost, "Blue"),
      marker(at(16), HistoryEventKind.HistoryEventKindTrackNew),
    ]);

    expect(hostileNew).toBeGreaterThan(unknownNew!);
    expect(unknownNew).toBeGreaterThan(friendLost!);
    expect(friendLost).toBeGreaterThan(plainNew!);
  });

  it("keeps every track marker below a sensor marker and above a late one", () => {
    const [late, hostileNew, sensor] = ranks([
      marker(at(10), HistoryEventKind.HistoryEventKindLate),
      marker(at(12), HistoryEventKind.HistoryEventKindTrackNew, "Red"),
      marker(at(14), HistoryEventKind.HistoryEventKindSensor),
    ]);

    expect(hostileNew).toBeGreaterThan(late!);
    expect(sensor).toBeGreaterThan(hostileNew!);
  });
});

describe("pressTarget", () => {
  const lanes = [entity("det-a", at(120), at(230)), entity("det-b", at(400), at(470))];

  const rows = shownRows(
    lanes.map((lane) => ({ kind: "entity", ...lane })),
    [],
  );

  const [first] = rowLayers(lanes[0]!, null);
  const spanTop = (i: number) => i * ROW_PX + first!.spans[0]!.top;

  const LABEL_PX = 144;

  const press = (x: number, y: number, now = NOW) =>
    pressTarget(WINDOW, rows, { at: at(x), x: x + LABEL_PX, y, msPerPx: 1_000, now }, LABEL_PX, 0);

  const pressLabel = (x: number, y: number) =>
    pressTarget(
      WINDOW,
      rows,
      { at: at(x - LABEL_PX), x, y, msPerPx: 1_000, now: NOW },
      LABEL_PX,
      0,
    );

  it("selects the row whose name is pressed and stays where it is", () => {
    const equallyNearBothSpans = ROW_PX;

    expect(pressLabel(37, equallyNearBothSpans)).toEqual({
      rowId: "det-b",
      rowKey: "entity:det-b",
      target: null,
      toggleDetectorId: null,
      pick: null,
    });
  });

  it("does nothing for a press beside the names below the last row", () => {
    expect(pressLabel(90, ROW_PX * 2 + 5)).toEqual({
      rowId: null,
      rowKey: null,
      target: null,
      toggleDetectorId: null,
      pick: null,
    });
  });

  it("selects a row pressed within 8 px of where it was alive, and goes into it", () => {
    // 5 px right of det-a's alive end and 3 px below its span
    expect(press(265, spanTop(0) + 12 + 3)).toEqual({
      rowId: "det-a",
      rowKey: "entity:det-a",
      target: { kind: "instant", at: at(260) },
      toggleDetectorId: null,
      pick: null,
    });

    // the second row, scrolled or not, is the one a row's height further down
    expect(press(472, spanTop(1) + 2).rowId).toBe("det-b");
  });

  it("goes to the instant under a press that misses every row by more than 8 px", () => {
    expect(press(512, spanTop(1))).toEqual({
      rowId: null,
      rowKey: null,
      target: { kind: "instant", at: at(512) },
      toggleDetectorId: null,
      pick: null,
    });
  });

  it("counts the right edge as live only while the timeline ends now", () => {
    expect(press(899, 10, NOW + 4_000).target).toEqual({ kind: "live" });
    expect(press(899, 10, NOW + 20 * 60_000).target).toEqual({ kind: "instant", at: at(899) });
  });
});

describe("timelineMessage", () => {
  const recorder = {
    available: true,
    error: null,
    paused: false,
    lanesError: null,
    snapshotCapped: false,
  };

  const shown = { recorded: true, drawn: true, incomplete: null };
  const incomplete = { ...shown, incomplete: { sent: 500, total: 3012 } };
  const gone = { recorded: true, drawn: false, incomplete: null };

  const silent = { recorded: false, drawn: false, incomplete: null };

  it("says the history is unavailable when it does not answer, over everything else", () => {
    expect(timelineMessage(incomplete, { ...recorder, error: "unavailable" })).toBe(
      "History unavailable",
    );
    expect(timelineMessage(shown, { ...recorder, available: false })).toBe("History unavailable");
  });

  it("says how many lanes are shown of how many there are when some are left out", () => {
    expect(timelineMessage(incomplete, recorder)).toBe("Showing 500 of 3,012");
    expect(timelineMessage(incomplete, { ...recorder, paused: true })).toBe("Showing 500 of 3,012");
  });

  it("says the map is incomplete when the instant shown left entities out, over left-out lanes", () => {
    expect(timelineMessage(incomplete, { ...recorder, snapshotCapped: true })).toBe(
      "Map incomplete",
    );
  });

  it("says recording is stopped only while the rows show nothing in the window", () => {
    expect(timelineMessage(gone, { ...recorder, paused: true })).toBe("Recording stopped");
    expect(timelineMessage(shown, { ...recorder, paused: true })).toBeNull();
  });

  it("says recording is stopped before the rows have loaded", () => {
    const loading = { recorded: null, drawn: null, incomplete: null };

    expect(timelineMessage(loading, { ...recorder, paused: true })).toBe("Recording stopped");
  });

  it("tells a view with nothing recorded from one recorded without detections or tracks", () => {
    expect(timelineMessage(silent, recorder)).toBe("No data");
    expect(timelineMessage(gone, recorder)).toBe("No detections or tracks");
    expect(timelineMessage(silent, { ...recorder, paused: true })).toBe("Recording stopped");
  });

  it("claims nothing about a view not known yet", () => {
    const unknownRecorded = { recorded: null, drawn: false, incomplete: null };
    const unknownDrawn = { recorded: false, drawn: null, incomplete: null };

    expect(timelineMessage(unknownRecorded, recorder)).toBeNull();
    expect(timelineMessage(unknownDrawn, recorder)).toBeNull();
  });

  it("says why the rows shown could not load again, under a history that does not answer", () => {
    const failed = { ...recorder, paused: true, lanesError: "[unavailable] service restarting" };

    expect(timelineMessage(incomplete, failed)).toBe(
      "Could not load lanes: [unavailable] service restarting",
    );
    expect(timelineMessage(gone, { ...failed, available: false })).toBe("History unavailable");
  });
});

describe("windowView", () => {
  const recorder = {
    available: true,
    error: null,
    paused: false,
    lanesError: null,
    snapshotCapped: false,
  };
  const BUCKET_MS = 10_000;

  const BEFORE = { from: WINDOW.from - 600_000, to: WINDOW.to - 600_000 };

  const bar = (t: number, changes: number) => ({ t, changes, late: 0, affiliations: {} });
  const noRows: LaneEntity[] = [];

  const answers = {
    bars: [bar(BEFORE.from + 40_000, 6)],
    bucketMs: BUCKET_MS,
    barsFor: BEFORE,
    rows: noRows,
    lanesFor: BEFORE,
    capped: null,
  };

  it("claims nothing from answers read for the window before a pan", () => {
    const view = windowView(WINDOW, answers);

    expect(view).toEqual({ recorded: null, drawn: null, incomplete: null, rowsKnown: false });
    expect(timelineMessage(view, recorder)).toBeNull();
  });

  it("counts a row drawn in the window even while its lanes were read for another", () => {
    const rows = [entity("trk-7", at(610), at(700))];

    expect(windowView(WINDOW, { ...answers, rows }).drawn).toBe(true);
  });

  it("draws no row for one alive only before the window", () => {
    const rows = [entity("det-g", WINDOW.from - 200_000, WINDOW.from - 90_000)];

    expect(windowView(WINDOW, { ...answers, rows, lanesFor: WINDOW }).drawn).toBe(false);
  });

  it("tells no data from no detections or tracks once both answers are read for the window", () => {
    const read = { ...answers, barsFor: WINDOW, lanesFor: WINDOW };
    const inWindow = windowView(WINDOW, { ...read, bars: [bar(at(430), 3)] });
    const beforeIt = windowView(WINDOW, { ...read, bars: [bar(WINDOW.from - 70_000, 9)] });

    expect(timelineMessage(inWindow, recorder)).toBe("No detections or tracks");
    expect(timelineMessage(beforeIt, recorder)).toBe("No data");
  });

  it("reads lanes that follow now as covering past the instant they were read up to", () => {
    const readEarlier = { from: WINDOW.from - 1_300, to: WINDOW.to - 135_000 };

    expect(
      windowView(WINDOW, { ...answers, lanesFor: { ...readEarlier, follows: true } }).rowsKnown,
    ).toBe(true);
    expect(windowView(WINDOW, { ...answers, lanesFor: readEarlier }).rowsKnown).toBe(false);
  });

  describe("a live window, while an answer is a poll ahead of the screen", () => {
    const live = { ...WINDOW, follows: true };
    const ahead = { from: WINDOW.from + 3_000, to: WINDOW.to + 3_000, follows: true };

    it("still knows its rows and bars", () => {
      const read = { ...answers, bars: [bar(at(430), 3)], barsFor: ahead, lanesFor: ahead };
      const view = windowView(live, read);

      expect(view.rowsKnown).toBe(true);
      expect(timelineMessage(view, recorder)).toBe("No detections or tracks");
    });

    it("knows nothing from an answer shorter than the window", () => {
      const shorter = { from: WINDOW.to - 300_000, to: WINDOW.to, follows: true };

      expect(windowView(live, { ...answers, lanesFor: shorter }).rowsKnown).toBe(false);
    });

    it("knows nothing from it once the window stopped following", () => {
      expect(windowView(WINDOW, { ...answers, lanesFor: ahead }).rowsKnown).toBe(false);
    });
  });
});
