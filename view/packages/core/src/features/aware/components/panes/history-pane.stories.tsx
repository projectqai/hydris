import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { fmtAgo, fmtClock } from "@hydris/ui/lib/time-format";
import { tap } from "@hydris/ui/storybook/pointer";
import { EntityComponent } from "@projectqai/proto/components";
import {
  HistoryEventKind,
  HistoryHistogramResponseSchema,
  HistoryLanesResponseSchema,
  HistoryRangeResponseSchema,
} from "@projectqai/proto/history";
import { ClassificationIdentity } from "@projectqai/proto/world";
import type { Decorator, Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { expect, fn, mocked, spyOn, userEvent, waitFor, within } from "storybook/test";

import { historyClient, worldClient } from "../../../../lib/api/world-client";
import { nextFrame, STORY_NOW } from "../../../../storybook/clock";
import { entity } from "../../../../storybook/entities";
import { coreProviders } from "../../../../storybook/providers";
import { recorderService } from "../../../../storybook/recorder";
import { acceptRuns, historyNeverAnswers } from "../../../../storybook/requests";
import { rewindTo, seed, seedEntities } from "../../../../storybook/seed";
import { type HistoryOverview, useHistoryStore } from "../../store/history-store";
import { useMapEngineStore } from "../../store/map-engine-store";
import { useSelectionStore } from "../../store/selection-store";
import type { LaneEntity, LaneRow } from "../../utils/history-lanes";
import { ROW_PX } from "../../utils/history-scene";
import { liveStreamsKey } from "../video-stream/media-session";
import { useLiveStreams, useSyncDelay } from "../video-stream/use-media-subscription";
import { HistoryPane } from "./history-pane";

// the engine served an earlier instant than the one asked for: the end of the recording
const REQUESTED_AT = STORY_NOW - 7 * 60_000 - 41_000;
const SERVED_AT = STORY_NOW - 12 * 60_000 - 17_000;
const WINDOW = { start: STORY_NOW - 15 * 60_000, end: STORY_NOW };
const RECORDED_FROM = STORY_NOW - 60 * 60_000;

const pausedAt = (recAt: number) => ({ recAt, wallAt: 0, rate: 10, paused: true, generation: 1 });

const OVERVIEW: HistoryOverview = {
  from: RECORDED_FROM,
  to: STORY_NOW,
  bucketMs: 60_000,
  bars: Array.from({ length: 60 }, (_, i) => ({
    t: RECORDED_FROM + i * 60_000,
    changes: 20 + ((i * 11) % 37),
    late: 0,
    affiliations: i % 3 === 0 ? { Unknown: 4, Red: i % 9 === 0 ? 2 : 0 } : {},
  })),
  markers: [
    {
      t: RECORDED_FROM + 41 * 60_000,
      kind: HistoryEventKind.HistoryEventKindAlert,
      id: "rad-2",
      label: "Rad 2",
    },
  ],
};

// the timeline as a seek leaves it; there is no node to poll
function seekedTo(state: Partial<ReturnType<typeof useHistoryStore.getState>>) {
  return async () => {
    seedEntities([entity("mast-3", { label: "Mast 3" })]);
    historyNeverAnswers();
    seed(useHistoryStore, {
      anchor: pausedAt(REQUESTED_AT),
      ...WINDOW,
      min: RECORDED_FROM,
      overview: OVERVIEW,
      available: true,
      ...state,
    });

    return rewindTo([entity("mast-3", { label: "Mast 3 (recorded)" })], SERVED_AT);
  };
}

const meta = {
  title: "Core/Aware/Panes/HistoryPane",
  component: HistoryPane,
  tags: ["!autodocs"],
  decorators: [
    (Story) => (
      <View style={{ width: 960, height: 260 }}>
        <Story />
      </View>
    ),
    coreProviders(),
  ],
} satisfies Meta<typeof HistoryPane>;

export default meta;

type Story = StoryObj<typeof meta>;

const BARS = Array.from({ length: 90 }, (_, i) => ({
  t: WINDOW.start + i * 10_000,
  changes: 4 + ((i * 7) % 13) + Math.floor(i / 6),
  late: 0,
  affiliations:
    i % 5 === 4
      ? {}
      : { Unknown: 2 + (i % 4), Blue: i % 3 === 0 ? 2 : 0, Red: i % 11 === 2 ? 1 : 0 },
}));

export const Default: Story = {
  beforeEach: seekedTo({ bars: BARS }),
};

export const ShowsTheServedInstant: Story = {
  beforeEach: seekedTo({
    bars: BARS,
    markers: [
      {
        t: REQUESTED_AT + 2_000,
        kind: HistoryEventKind.HistoryEventKindTrackNew,
        id: "k-9",
        label: "Kilo 9",
      },
      {
        t: SERVED_AT - 3_000,
        kind: HistoryEventKind.HistoryEventKindAlert,
        id: "rad-2",
        label: "Rad 2",
      },
    ],
  }),
  play: async ({ canvas }) => {
    const time = canvas.getByTestId("scrubber-time");

    await expect(time).toHaveTextContent(fmtClock(SERVED_AT));
    await expect(time).toHaveTextContent("Alert · Rad 2");
    await expect(time).not.toHaveTextContent("Kilo 9");
    // how long ago the shown instant was, not the asked one
    await waitFor(() => expect(time).toHaveTextContent(fmtAgo(Date.now() - SERVED_AT)));
  },
};

export const ShowsAFailedSeek: Story = {
  beforeEach: seekedTo({ seekError: { at: REQUESTED_AT, reason: "deadline exceeded" } }),
  play: async ({ canvas }) => {
    const time = canvas.getByTestId("scrubber-time");

    await expect(time).toHaveTextContent(fmtClock(SERVED_AT));
    await expect(time).toHaveTextContent(
      `Could not show ${fmtClock(REQUESTED_AT)}: deadline exceeded`,
    );
  },
};

export const ShowsTheHistoryUnavailable: Story = {
  beforeEach: seekedTo({ error: "unavailable" }),
  play: async ({ canvas }) => {
    await expect(await canvas.findByTestId("timeline-message")).toHaveTextContent(
      "History unavailable",
    );
  },
};

export const ShowsTheMapIncomplete: Story = {
  beforeEach: seekedTo({ bars: BARS, snapshotCapped: true }),
  play: async ({ canvas }) => {
    await expect(await canvas.findByTestId("timeline-message")).toHaveTextContent("Map incomplete");
  },
};

export const ShowsLateChanges: Story = {
  beforeEach: seekedTo({
    bars: BARS.map((bar, i) => ({ ...bar, late: i % 3 === 1 ? Math.ceil(bar.changes / 3) : 0 })),
    overview: {
      ...OVERVIEW,
      bars: OVERVIEW.bars.map((bar, i) => ({
        ...bar,
        late: i % 4 === 1 ? Math.ceil(bar.changes / 3) : 0,
      })),
    },
    markers: [
      {
        t: STORY_NOW - 13 * 60_000,
        kind: HistoryEventKind.HistoryEventKindTrackNew,
        id: "k-9",
        label: "Kilo 9",
      },
      {
        t: SERVED_AT - 4_000,
        kind: HistoryEventKind.HistoryEventKindLate,
        id: "rad-4",
        label: "Rad 4",
      },
      {
        t: STORY_NOW - 3 * 60_000,
        kind: HistoryEventKind.HistoryEventKindLate,
        id: "rad-5",
        label: "Rad 5",
      },
    ],
  }),
  play: async ({ canvas }) => {
    await expect(canvas.getByTestId("scrubber-time")).toHaveTextContent("Late · Rad 4");
  },
};

// the recorder started nine minutes ago, so the time before it is not recorded
const STARTED_AT = STORY_NOW - 9 * 60_000;

function withRecorderMetrics(state: { paused: boolean; dropped: number }) {
  return () => {
    const recorded = <T extends { t: number }>(bars: T[]) =>
      bars.filter((bar) => bar.t >= STARTED_AT);

    seedEntities([
      entity("mast-3", { label: "Mast 3" }),
      recorderService({ bytes: 3 * 2 ** 20, budget: 4 * 2 ** 30, ...state }),
    ]);
    historyNeverAnswers();
    seed(useHistoryStore, {
      ...WINDOW,
      min: STARTED_AT,
      overview: { ...OVERVIEW, from: STARTED_AT, bars: recorded(OVERVIEW.bars), markers: [] },
      bars: recorded(BARS),
      available: true,
    });
  };
}

export const ShowsTheRecordersState: Story = {
  beforeEach: withRecorderMetrics({ paused: true, dropped: 7 }),
  play: async ({ canvas }) => {
    // live has no instant of its own to show: no clock
    await expect(canvas.getByTestId("scrubber-time")).toHaveTextContent(
      /^live · 3\.1 MB \/ 4\.3 GB · recording stopped · 7 dropped$/,
    );
    await expect(canvas.getByTestId("timeline-message")).toHaveTextContent("Recording stopped");
    await expect(canvas.getByRole("button", { name: "Rec, resume recording" })).toBeVisible();
  },
};

// history answers but the recorder has not reported: REC cannot say what pressing it would do
export const RecWaitsForTheRecordersState: Story = {
  beforeEach: () => {
    acceptRuns();
    historyNeverAnswers();
    seedEntities([entity("mast-3", { label: "Mast 3" })]);
    seed(useHistoryStore, {
      ...WINDOW,
      min: RECORDED_FROM,
      overview: OVERVIEW,
      bars: BARS,
      available: true,
    });
  },
  play: async ({ canvas }) => {
    const rec = canvas.getByRole("button", { name: "Rec, recorder state unknown" });

    await expect(rec).toBeDisabled();
    await userEvent.click(rec, { pointerEventsCheck: 0 });
    await nextFrame();
    await expect(worldClient.runTask).not.toHaveBeenCalled();
  },
};

const ago = (minutes: number) => STORY_NOW - minutes * 60_000;

const DET_A: LaneEntity = {
  id: "det-a",
  label: "Drone 4",
  identity: ClassificationIdentity.ClassificationIdentityHostile,
  alive: [[ago(11), ago(9)]],
  current: [
    [ago(11), ago(10.5)],
    [ago(10), ago(9.5)],
  ],
};

const DET_B: LaneEntity = {
  id: "det-b",
  label: "Drone 7",
  identity: ClassificationIdentity.ClassificationIdentityUnknown,
  alive: [[ago(5.5), ago(3)]],
  current: [[ago(5), ago(4)]],
};

const lane = (
  id: string,
  label: string,
  identity: ClassificationIdentity,
  alive: [number, number],
  current: [number, number][],
): LaneEntity => ({
  id,
  label,
  identity,
  alive: [[ago(alive[0]), ago(alive[1])]],
  current: current.map(([from, to]) => [ago(from), ago(to)]),
});

const CAMERA_1: LaneRow = {
  kind: "detector",
  id: "cam-1",
  label: "Camera 1",
  identity: ClassificationIdentity.ClassificationIdentityHostile,
  alive: [...DET_A.alive, ...DET_B.alive],
  current: [...DET_A.current, ...DET_B.current],
  taxonomies: [
    {
      taxonomy: "vehicle.unmanned.air",
      identity: ClassificationIdentity.ClassificationIdentityHostile,
      alive: [...DET_A.alive, ...DET_B.alive],
      current: [...DET_A.current, ...DET_B.current],
      entities: [DET_A, DET_B],
    },
  ],
};

const WINDOW_LANES: LaneRow[] = [
  ...[
    lane(
      "trk-15",
      "Track 15",
      ClassificationIdentity.ClassificationIdentityPending,
      [2.5, 0.2],
      [[2.5, 0.2]],
    ),
    lane(
      "trk-12",
      "Track 12",
      ClassificationIdentity.ClassificationIdentityFriend,
      [14.5, 0.5],
      [
        [14.5, 9],
        [7.5, 0.5],
      ],
    ),
    lane(
      "ves-3",
      "Vessel 3",
      ClassificationIdentity.ClassificationIdentityNeutral,
      [8.5, 1],
      [[8.5, 6]],
    ),
    lane(
      "det-c",
      "Drone 9",
      ClassificationIdentity.ClassificationIdentitySuspect,
      [4.5, 1.5],
      [[4.5, 3.8]],
    ),
    lane(
      "rad-2",
      "Rad 2",
      ClassificationIdentity.ClassificationIdentityInvalid,
      [13, 2],
      [[13, 2]],
    ),
  ].map((entityLane): LaneRow => ({ kind: "entity", ...entityLane })),
  CAMERA_1,
];

const ENTITIES_BUT_THE_CAMERA = [
  entity("det-a", { label: "Drone 4" }),
  entity("det-b", { label: "Drone 7" }),
];

function withLanes(
  capped: { sent: number; total: number } | null,
  openDetectors: readonly string[] = ["cam-1"],
) {
  return async () => {
    const cleanup = await seekedTo({
      bars: BARS,
      lanes: { rows: WINDOW_LANES, capped },
      lanesFor: {
        from: WINDOW.start,
        to: WINDOW.end,
        follows: false,
        answeredAt: WINDOW.end,
      },
      openDetectors,
    })();

    seedEntities(ENTITIES_BUT_THE_CAMERA);
    seed(useSelectionStore, { selectedEntityId: "det-b" });

    return cleanup;
  };
}

export const ShowsTheRows: Story = {
  beforeEach: withLanes(null),
  play: async ({ canvas }) => {
    const label = (key: string, name: string) =>
      within(canvas.getByTestId(`history-row-${key}`)).getByText(name);

    await expect(label("detector:cam-1", "Camera 1")).not.toHaveAttribute("aria-current");
    await expect(
      label("taxonomy:cam-1/vehicle.unmanned.air", "Vehicle · Unmanned · Air"),
    ).toHaveAttribute("aria-current", "true");
    await expect(label("entity:trk-12", "Track 12")).not.toHaveAttribute("aria-current");
    await expect(canvas.queryByTestId("timeline-message")).toBeNull();
    await expect(canvas.getByTestId("history-legend")).toHaveTextContent("Hostile");
    await expect(canvas.getByTestId("history-legend").textContent).not.toMatch(/\d/);
  },
};

export const MarksTheSelectionOnItsClosedDetector: Story = {
  beforeEach: withLanes(null, []),
  play: async ({ canvas }) => {
    const detector = await canvas.findByTestId("history-row-detector:cam-1");

    await expect(within(detector).getByText("Camera 1")).toHaveAttribute("aria-current", "true");
    await expect(
      within(canvas.getByTestId("history-row-entity:trk-12")).getByText("Track 12"),
    ).not.toHaveAttribute("aria-current");
  },
};

export const SpacePlaysAndPauses: Story = {
  beforeEach: withLanes(null, []),
  play: async ({ canvas, step }) => {
    const togglePlay = fn();
    useHistoryStore.setState({ togglePlay });

    const slider = await canvas.findByRole("slider");
    const rows = canvas.getByRole("tree", { name: "Timeline rows" });

    await step("with nothing focused", async () => {
      if (document.activeElement instanceof HTMLElement) document.activeElement.blur();

      await userEvent.keyboard(" ");
      await expect(togglePlay).toHaveBeenCalledTimes(1);
    });

    await step("on the timeline, without pressing it", async () => {
      const anchor = useHistoryStore.getState().anchor;
      slider.focus();
      await userEvent.keyboard(" ");
      await expect(togglePlay).toHaveBeenCalledTimes(2);
      await new Promise((resolve) => setTimeout(resolve, 300));
      await expect(useHistoryStore.getState().anchor).toBe(anchor);
    });

    await step("on the rows", async () => {
      rows.focus();
      await userEvent.keyboard(" ");
      await expect(togglePlay).toHaveBeenCalledTimes(3);
    });

    await step("not inside an open dialog", async () => {
      const dialog = document.createElement("div");
      dialog.setAttribute("role", "dialog");
      dialog.setAttribute("aria-modal", "true");
      dialog.tabIndex = -1;
      document.body.append(dialog);
      dialog.focus();

      await userEvent.keyboard(" ");
      dialog.remove();
      await expect(togglePlay).toHaveBeenCalledTimes(3);
    });
  },
};

export const NavigatesTheRowsByKey: Story = {
  beforeEach: withLanes(null, []),
  play: async ({ canvas, step }) => {
    const list = await canvas.findByRole("tree", { name: "Timeline rows" });
    const indexOf = (name: string) =>
      within(list)
        .getAllByRole("treeitem")
        .findIndex((item) => within(item).queryByText(name) !== null);

    const press = async (key: string, times = 1) => {
      for (let i = 0; i < times; i++) await userEvent.keyboard(key);
    };

    const items = () => within(list).getAllByRole("treeitem");
    const cursorOn = (item: HTMLElement) =>
      expect(list).toHaveAttribute("aria-activedescendant", item.id);

    const track = indexOf("Track 12");

    // the camera's row is last, so End reaches it and Up leaves it
    await expect(indexOf("Camera 1")).toBe(items().length - 1);
    await expect(track).toBeGreaterThan(0);

    await step("Down to a track and Enter selects it", async () => {
      list.focus();
      await press("{Home}");
      await press("{ArrowDown}", track);
      await press("{Enter}");

      await waitFor(() =>
        expect(
          within(canvas.getByTestId("history-row-entity:trk-12")).getByText("Track 12"),
        ).toHaveAttribute("aria-current", "true"),
      );
    });

    await step("End goes to the last row, Up to the one above it, Home to the first", async () => {
      list.focus();
      await press("{End}");
      await cursorOn(items().at(-1)!);
      await press("{ArrowUp}");
      await cursorOn(items().at(-2)!);
      await press("{Home}");
      await cursorOn(items()[0]!);
    });

    await step("Enter on a detector opens it", async () => {
      await press("{End}");
      await press("{Enter}");

      await waitFor(() =>
        expect(canvas.getByTestId("history-row-taxonomy:cam-1/vehicle.unmanned.air")).toBeVisible(),
      );
    });
  },
};

export const KeepsTheKeyCursorOnItsRow: Story = {
  beforeEach: withLanes(null, []),
  play: async ({ canvas }) => {
    const list = await canvas.findByRole("tree", { name: "Timeline rows" });
    const track = within(list)
      .getAllByRole("treeitem")
      .findIndex((item) => within(item).queryByText("Track 12") !== null);

    list.focus();
    await userEvent.keyboard("{Home}");

    for (let i = 0; i < track; i++) await userEvent.keyboard("{ArrowDown}");

    await expect(list).toHaveAttribute("aria-activedescendant", "history-row-item-entity:trk-12");

    const shown = useHistoryStore.getState().lanes!;
    const newcomer: LaneRow = {
      kind: "entity",
      id: "trk-31",
      label: "Track 31",
      identity: ClassificationIdentity.ClassificationIdentityUnknown,
      alive: [[STORY_NOW - 20_000, STORY_NOW]],
      current: [],
    };

    useHistoryStore.setState({ lanes: { ...shown, rows: [newcomer, ...shown.rows] } });

    await waitFor(() => expect(within(list).getByText("Track 31")).toBeVisible());
    await expect(list).toHaveAttribute("aria-activedescendant", "history-row-item-entity:trk-12");
  },
};

export const MovesTheKeyCursorToAPressedRow: Story = {
  beforeEach: withLanes(null, []),
  play: async ({ canvas, step }) => {
    const list = await canvas.findByRole("tree", { name: "Timeline rows" });
    const items = () => within(list).getAllByRole("treeitem");
    const ringed = () => items().filter((item) => item.className.includes("ring-1")).length;
    const row = (key: string) => canvas.getByTestId(`history-row-${key}`);
    const cursorOn = (key: string) =>
      expect(list).toHaveAttribute("aria-activedescendant", row(key).id);

    const ON_TRACK_12 = 0.6;
    const BEFORE_DRONE_9 = 0.3;

    const pressAt = async (key: string, fromNames: number) => {
      const box = row(key).getBoundingClientRect();
      const names = row(key).firstElementChild!.getBoundingClientRect();

      await tap({
        clientX: names.right + (box.right - names.right) * fromNames,
        clientY: box.top + box.height / 2,
      });
    };

    await waitFor(() =>
      expect(canvas.getByTestId("history-row-spans").querySelector("canvas")).not.toBeNull(),
    );
    await nextFrame();

    list.focus();
    await userEvent.keyboard("{Home}");
    await expect(ringed()).toBe(1);

    await step("a press on a name moves it there, hidden", async () => {
      const box = within(row("entity:ves-3")).getByText("Vessel 3").getBoundingClientRect();

      await tap({ clientX: box.left + 4, clientY: box.top + box.height / 2 });

      await waitFor(() => expect(ringed()).toBe(0));
      await cursorOn("entity:ves-3");
    });

    await step("the next key moves on from the pressed row", async () => {
      const next = items()[items().indexOf(row("entity:ves-3")) + 1]!;

      await userEvent.keyboard("{ArrowDown}");

      await waitFor(() => expect(ringed()).toBe(1));
      await expect(list).toHaveAttribute("aria-activedescendant", next.id);
    });

    await step("a press on a bar moves it there", async () => {
      await pressAt("entity:trk-12", ON_TRACK_12);

      await waitFor(() => cursorOn("entity:trk-12"));
    });

    await step("a press beside a row's bar only seeks and leaves it", async () => {
      await pressAt("entity:det-c", BEFORE_DRONE_9);
      await nextFrame();

      await cursorOn("entity:trk-12");
    });
  },
};

export const StepsTimeByArrowKeysFromTheRows: Story = {
  beforeEach: withLanes(null, []),
  play: async ({ canvas }) => {
    const list = await canvas.findByRole("tree", { name: "Timeline rows" });

    await waitFor(() =>
      expect(canvas.getByTestId("history-row-spans").querySelector("canvas")).not.toBeNull(),
    );
    await nextFrame();

    const box = within(list).getByText("Vessel 3").getBoundingClientRect();

    await tap({ clientX: box.left + 4, clientY: box.top + box.height / 2 });
    await expect(list).toHaveFocus();

    const seek = spyOn(useHistoryStore.getState(), "seek");
    const cursor = list.getAttribute("aria-activedescendant");

    await userEvent.keyboard("{ArrowRight}");

    await waitFor(() => expect(seek).toHaveBeenCalledTimes(1));
    await expect(list, "the row cursor stays").toHaveAttribute("aria-activedescendant", cursor);
  },
};

export const OpensADetectorByItsName: Story = {
  beforeEach: withLanes(null, []),
  play: async ({ canvas }) => {
    const detector = await canvas.findByTestId("history-row-detector:cam-1");

    await expect(
      canvas.queryByTestId("history-row-taxonomy:cam-1/vehicle.unmanned.air"),
    ).toBeNull();

    await waitFor(() =>
      expect(canvas.getByTestId("history-row-spans").querySelector("canvas")).not.toBeNull(),
    );
    await nextFrame();

    const box = within(detector).getByText("Camera 1").getBoundingClientRect();

    await tap({ clientX: box.left + 4, clientY: box.top + box.height / 2 });

    await waitFor(() =>
      expect(canvas.getByTestId("history-row-taxonomy:cam-1/vehicle.unmanned.air")).toBeVisible(),
    );
    await expect(useSelectionStore.getState().selectedEntityId, "shown on the map").toBe("cam-1");
  },
};

// more entities in the window than the engine sends
export const ShowsSomeRowsLeftOut: Story = {
  beforeEach: withLanes({ sent: 6, total: 9 }),
  play: async ({ canvas }) => {
    await expect(canvas.getByTestId("timeline-message")).toHaveTextContent("Showing 6 of 9");
  },
};

// history imported from two weeks back, so the recording starts with it and "all" opens on it
const IMPORTED_FROM = STORY_NOW - (14 * 24 + 2.6) * 60 * 60_000;

const importedLane = (entityId: string, label: string, [from, until]: [number, number]) => ({
  entityId,
  label,
  identity: ClassificationIdentity.ClassificationIdentityUnknown,
  alive: [
    {
      from: timestampFromMs(IMPORTED_FROM + from * 1000),
      until: timestampFromMs(IMPORTED_FROM + until * 1000),
    },
  ],
});

// two imported rows, the whole recording in view
function answersImportedRows() {
  mocked(historyClient.range).mockResolvedValue(
    create(HistoryRangeResponseSchema, {
      min: timestampFromMs(IMPORTED_FROM),
      max: timestampFromMs(STORY_NOW),
    }),
  );
  mocked(historyClient.histogram).mockResolvedValue(
    create(HistoryHistogramResponseSchema, { bucketMs: 10_000 }),
  );
  mocked(historyClient.lanes).mockResolvedValue(
    create(HistoryLanesResponseSchema, {
      lanes: [
        importedLane("sensor-1", "nothing detected", [40, 100]),
        importedLane("sensor-2", "Sensor 2", [52, 58]),
      ],
    }),
  );
  useHistoryStore.getState().setWindow("all");
}

export const ShowsTheRecordingsStartBesideTheNames: Story = {
  beforeEach: answersImportedRows,
  play: async ({ canvas }) => {
    const row = await canvas.findByTestId("history-row-entity:sensor-1");
    const name = within(row).getByText("nothing detected");

    // a row draws once the panes are measured, and its name is as wide as they say from then on
    await waitFor(() =>
      expect(canvas.getByTestId("history-row-spans").querySelector("canvas")).not.toBeNull(),
    );
    await nextFrame();

    const overlay = name.parentElement!.getBoundingClientRect();

    await tap({ clientX: overlay.right + 3, clientY: overlay.top + overlay.height / 2 });

    await waitFor(() => expect(name).toHaveAttribute("aria-current", "true"));
  },
};

export const SelectsARowByItsName: Story = {
  beforeEach: answersImportedRows,
  play: async ({ canvas }) => {
    const row = await canvas.findByTestId("history-row-entity:sensor-1");
    const name = within(row).getByText("nothing detected");

    await waitFor(() =>
      expect(canvas.getByTestId("history-row-spans").querySelector("canvas")).not.toBeNull(),
    );
    await nextFrame();

    const seek = spyOn(useHistoryStore.getState(), "seek");
    const box = name.getBoundingClientRect();

    await tap({ clientX: box.left + 4, clientY: box.top + box.height / 2 });

    await waitFor(() => expect(name).toHaveAttribute("aria-current", "true"));
    await nextFrame();
    await expect(seek).not.toHaveBeenCalled();
  },
};

export const SelectsARowByItsNameAfterAScroll: Story = {
  beforeEach: withLanes(null),
  play: async ({ canvas }) => {
    const list = await canvas.findByTestId("history-rows");
    const name = within(canvas.getByTestId("history-row-entity:rad-2")).getByText("Rad 2");

    list.scrollTop = list.scrollHeight;
    await waitFor(() => expect(list.scrollTop).toBeGreaterThan(0));
    await nextFrame();

    const box = name.getBoundingClientRect();

    await tap({ clientX: box.left + 4, clientY: box.top + box.height / 2 });

    await waitFor(() => expect(name).toHaveAttribute("aria-current", "true"));
  },
};

const WHOLE_ROWS_ABOVE_PX = 3 * ROW_PX;

const SHORT: Decorator = (Story) => (
  <View style={{ height: 180 }}>
    <Story />
  </View>
);

export const KeepsItsScrollWhenTheRowsReorder: Story = {
  beforeEach: withLanes(null),
  decorators: [SHORT],
  play: async ({ canvas }) => {
    const list = await canvas.findByTestId("history-rows");

    list.scrollTop = WHOLE_ROWS_ABOVE_PX;
    await waitFor(() => expect(list.scrollTop).toBe(WHOLE_ROWS_ABOVE_PX));
    await nextFrame();

    const shown = useHistoryStore.getState().lanes!;
    await expect(canvas.getAllByRole("treeitem")[0]).toHaveAccessibleName("Track 15");
    useHistoryStore.setState({ lanes: { ...shown, rows: shown.rows.toReversed() } });

    await waitFor(() =>
      expect(canvas.getAllByRole("treeitem")[0]).toHaveAccessibleName("Camera 1"),
    );
    await nextFrame();
    await expect(list.scrollTop).toBe(WHOLE_ROWS_ABOVE_PX);
  },
};

export const SelectsNoRowScrolledOutAbove: Story = {
  beforeEach: withLanes(null),
  decorators: [SHORT],
  play: async ({ canvas }) => {
    const list = await canvas.findByTestId("history-rows");

    useSelectionStore.setState({ selectedEntityId: null });
    list.scrollTop = WHOLE_ROWS_ABOVE_PX;
    await waitFor(() => expect(list.scrollTop).toBe(WHOLE_ROWS_ABOVE_PX));
    await nextFrame();

    const box = list.getBoundingClientRect();
    const seek = spyOn(useHistoryStore.getState(), "seek");

    await tap({ clientX: box.left + 8, clientY: box.top - 3 });
    await nextFrame();
    await expect(seek, "a press above the names seeks nothing").not.toHaveBeenCalled();

    await tap({ clientX: box.right - 12, clientY: box.top - 3 });
    await waitFor(() => expect(seek, "a press on the marker strip seeks").toHaveBeenCalled());

    await expect(useSelectionStore.getState().selectedEntityId).toBeNull();
  },
};

export const ShowsARowPickedByItsNameOnTheMap: Story = {
  beforeEach: () => {
    answersImportedRows();
    seedEntities([
      entity("sensor-1", {
        label: "nothing detected",
        geo: { latitude: 54.3366, longitude: 25.084 },
      }),
    ]);
  },
  play: async ({ canvas }) => {
    const row = await canvas.findByTestId("history-row-entity:sensor-1");
    const name = within(row).getByText("nothing detected");

    await waitFor(() =>
      expect(canvas.getByTestId("history-row-spans").querySelector("canvas")).not.toBeNull(),
    );
    await nextFrame();

    const box = name.getBoundingClientRect();

    await tap({ clientX: box.left + 4, clientY: box.top + box.height / 2 });

    await waitFor(() =>
      expect(useMapEngineStore.getState().flyToTarget).toMatchObject({
        lat: 54.3366,
        lng: 25.084,
      }),
    );
  },
};

// the pane dragged down to a strip
const STRIP: Decorator = (Story) => (
  <View style={{ height: 48 }}>
    <Story />
  </View>
);

const STRIP_MARKERS = [
  { t: ago(13.2), kind: HistoryEventKind.HistoryEventKindLate, id: "rad-4", label: "Rad 4" },
  { t: ago(9.6), kind: HistoryEventKind.HistoryEventKindTrackNew, id: "k-9", label: "Kilo 9" },
  { t: ago(6.4), kind: HistoryEventKind.HistoryEventKindAlert, id: "rad-2", label: "Rad 2" },
  { t: ago(2.1), kind: HistoryEventKind.HistoryEventKindLate, id: "rad-5", label: "Rad 5" },
];

export const CollapsedLive: Story = {
  decorators: [STRIP],
  beforeEach: () => {
    seedEntities([
      recorderService({ bytes: 3 * 2 ** 20, budget: 4 * 2 ** 30, paused: false, dropped: 0 }),
    ]);
    historyNeverAnswers();
    seed(useHistoryStore, {
      ...WINDOW,
      min: RECORDED_FROM,
      bars: BARS,
      markers: STRIP_MARKERS,
      available: true,
    });
  },
  play: async ({ canvas }) => {
    const strip = within(await canvas.findByTestId("history-minimal"));

    await userEvent.click(strip.getByRole("button", { name: "synced; switch to unsynchronized" }));

    await expect(
      await strip.findByRole("button", { name: "unsynchronized; switch to synced" }),
    ).toBeVisible();
  },
};

// panned two minutes into the past, so the window no longer ends now
export const CollapsedRewound: Story = {
  decorators: [STRIP],
  beforeEach: seekedTo({
    range: { span: 15 * 60_000, end: ago(2) },
    start: ago(17),
    end: ago(2),
    follows: false,
    bars: BARS.map((bar) => ({ ...bar, t: bar.t - 2 * 60_000 })),
    markers: STRIP_MARKERS,
  }),
};

// two live cameras as late as the engine measures them, played in step at the node's delay
function liveCameras(latencies: [number, number], delayMs: number) {
  return () => {
    seedEntities(
      latencies.map((latencyMs, i) =>
        entity(`cam-${i + 1}`, {
          stream: {
            streams: [{ component: EntityComponent.EntityComponentVideoFrame, latencyMs }],
          },
        }),
      ),
    );
    mocked(useLiveStreams).mockReturnValue(
      liveStreamsKey([
        { entityId: "cam-1", component: "video_frame" },
        { entityId: "cam-2", component: "video_frame" },
      ]),
    );
    mocked(useSyncDelay).mockReturnValue(delayMs);
    historyNeverAnswers();
    seed(useHistoryStore, {
      ...WINDOW,
      min: RECORDED_FROM,
      overview: OVERVIEW,
      bars: BARS,
      available: true,
    });
  };
}

// a camera too late for the node to wait for holds the others up
export const ShowsASyncStall: Story = {
  beforeEach: liveCameras([35, 1960], 2000),
};

export const BackToLive: Story = {
  beforeEach: seekedTo({}),
  play: async ({ canvas }) => {
    await userEvent.click(canvas.getByRole("button", { name: "Back to live" }));

    await expect(canvas.getByTestId("scrubber-time")).toHaveTextContent("live");
  },
};
