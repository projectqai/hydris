import type { Meta, StoryObj } from "@storybook/react-native-web-vite";
import { View } from "react-native";
import { makeMutable } from "react-native-reanimated";
import { expect, fn, userEvent, waitFor } from "storybook/test";

import type { TimeWindow } from "../lib/time-window";
import { tokenColor } from "../lib/token-color";
import { drag } from "../storybook/pointer";
import {
  TimeTrack,
  TimeTrackAxis,
  type TimeTrackCommit,
  TimeTrackContent,
  type TimeTrackGlyph,
  TimeTrackGlyphs,
  TimeTrackGrid,
  TimeTrackIndicator,
  type TimeTrackLayer,
  type TimeTrackLine,
  TimeTrackLiveEdge,
  TimeTrackPlayhead,
  TimeTrackSpans,
} from "./time-track";

const MINUTE = 60_000;
const STEP = 10_000;
const NOW = Date.UTC(2026, 9, 9, 12, 0, 0);

// 15 minutes, the playhead a little before the middle
const WINDOW = { from: NOW - 15 * MINUTE, to: NOW };
const VALUE = WINDOW.from + 6 * MINUTE + 17_000;
const RECORDED_FROM = NOW - 40 * MINUTE;

const BARS: TimeTrackLayer = {
  paint: { color: tokenColor("milsymbol-friend"), opacity: 0.6 },
  gapPx: 1,
  minWidthPx: 1,
  spans: Array.from({ length: 90 }, (_, i) => {
    const height = 12 + ((i * 7) % 29);

    return {
      from: WINDOW.from + i * STEP,
      to: WINDOW.from + (i + 1) * STEP,
      top: 52 - height,
      height,
    };
  }),
};

const ROW: TimeTrackLayer = {
  paint: { color: tokenColor("milsymbol-hostile") },
  minWidthPx: 2,
  spans: [
    { from: WINDOW.from + 2 * MINUTE, to: WINDOW.from + 5 * MINUTE, top: 56, height: 4 },
    { from: WINDOW.from + 9 * MINUTE, to: WINDOW.from + 13 * MINUTE, top: 56, height: 4 },
  ],
};

// the recording starts two minutes into the window
const NOT_RECORDED: TimeTrackLayer = {
  paint: { color: tokenColor("milsymbol-neutral"), opacity: 0.65, stroke: 1, hatch: 6 },
  spans: [{ from: WINDOW.from - 15 * MINUTE, to: WINDOW.from + 2 * MINUTE, top: 0, height: 60 }],
};

const ACTIVITY: TimeTrackLine = {
  paint: { color: tokenColor("milsymbol-unknown"), stroke: 1 },
  points: Array.from({ length: 16 }, (_, i) => ({
    at: WINDOW.from + i * MINUTE,
    y: 6 + ((i * 5) % 9),
  })),
};

const GLYPHS: TimeTrackGlyph[] = [
  {
    at: WINDOW.from + 4 * MINUTE,
    figure: "triangle",
    rank: 2,
    paints: [{ color: tokenColor("milsymbol-hostile") }],
  },
  {
    at: WINDOW.from + 11 * MINUTE,
    figure: "circle",
    rank: 1,
    paints: [{ color: tokenColor("milsymbol-unknown"), stroke: 1.5 }],
  },
];

const content = (
  <TimeTrackContent>
    <TimeTrackGrid />
    <TimeTrackSpans layers={[NOT_RECORDED, BARS, ROW]} lines={[ACTIVITY]} />
    <TimeTrackIndicator />
    <TimeTrackGlyphs glyphs={GLYPHS} />
  </TimeTrackContent>
);

const LIMITS = { minSpan: MINUTE, bounds: { from: RECORDED_FROM, to: NOW } };

const onWindowChange = fn<(window: TimeWindow) => void>();
const onCommit = fn<(commit: TimeTrackCommit) => void>();

// three quarters down lands on the content, below the axis
function along(track: HTMLElement, ratio: number) {
  const rect = track.getBoundingClientRect();

  return { clientX: rect.left + ratio * rect.width, clientY: rect.top + rect.height * 0.75 };
}

const ctrlWheel = (track: HTMLElement) =>
  new WheelEvent("wheel", {
    deltaY: -12,
    ctrlKey: true,
    clientX: along(track, 0.4).clientX,
    bubbles: true,
    cancelable: true,
  });

const meta = {
  title: "UI/Controls/TimeTrack",
  component: TimeTrack,
  args: {
    window: WINDOW,
    value: makeMutable<number | null>(VALUE),
    limits: () => LIMITS,
    step: STEP,
    min: RECORDED_FROM,
    valueNow: VALUE,
    valueText: "11:51:17",
    accessibilityLabel: "Recording",
    className: "flex-1",
    onCommit,
    onLive: fn(),
    onScrubStart: fn(),
    onScrub: fn(),
    onScrubEnd: fn(),
    onTogglePlay: fn(),
    onWindowChange,
    children: (
      <>
        <TimeTrackAxis />
        {content}
        <TimeTrackPlayhead />
      </>
    ),
  },
  decorators: [
    (Story) => (
      <View style={{ width: 720, height: 84 }}>
        <Story />
      </View>
    ),
  ],
} satisfies Meta<typeof TimeTrack>;

export default meta;

type Story = StoryObj<typeof meta>;

export const Default: Story = {
  play: async ({ args, canvas, step }) => {
    const track = canvas.getByRole("slider", { name: "Recording" });

    await step("an arrow moves the playhead one step, Home to the start, End to now", async () => {
      track.focus();
      await userEvent.keyboard("{ArrowLeft}");
      await waitFor(() =>
        expect(args.onCommit).toHaveBeenLastCalledWith({ at: VALUE - STEP, point: null }),
      );
      await userEvent.keyboard("{ArrowRight}");
      await waitFor(() =>
        expect(args.onCommit).toHaveBeenLastCalledWith({ at: VALUE + STEP, point: null }),
      );
      await userEvent.keyboard("{Home}");
      await waitFor(() =>
        expect(args.onCommit).toHaveBeenLastCalledWith({ at: RECORDED_FROM, point: null }),
      );
      await userEvent.keyboard("{End}");
      await expect(args.onLive).toHaveBeenCalledTimes(1);
    });

    await step("a drag scrubs to the instant under the pointer", async () => {
      await drag(along(track, 0.6), along(track, 0.25), { steps: 4, delay: 30 });
      await waitFor(() => expect(args.onScrubEnd).toHaveBeenCalledTimes(1));
      await expect(args.onScrubStart).toHaveBeenCalledTimes(1);

      const span = WINDOW.to - WINDOW.from;

      // within a px of the instant a quarter along
      await expect(args.onScrub).toHaveBeenLastCalledWith(
        expect.closeTo(WINDOW.from + 0.25 * span, -Math.log10(span / 720)),
      );
    });

    await step(
      "a drag up neither scrubs nor seeks, so a list in the track can scroll",
      async () => {
        const commits = onCommit.mock.calls.length;
        const from = along(track, 0.5);

        await drag(from, { ...from, clientY: from.clientY - 24 }, { steps: 4, delay: 30 });
        await new Promise((resolve) => setTimeout(resolve, 200));

        await expect(args.onCommit).toHaveBeenCalledTimes(commits);
        await expect(args.onScrubStart).toHaveBeenCalledTimes(1);
      },
    );
    await step("a zoom asks for its window once, when it settles", async () => {
      const before = onWindowChange.mock.calls.length;

      // a trackpad pinch, which is a scroll with ctrl held, every frame for 1.2 s
      for (let i = 0; i < 72; i++) {
        track.dispatchEvent(ctrlWheel(track));
        await new Promise((resolve) => setTimeout(resolve, 1_200 / 72));
      }

      await expect(args.onWindowChange).toHaveBeenCalledTimes(before);

      await waitFor(() => expect(args.onWindowChange).toHaveBeenCalledTimes(before + 1));
      await new Promise((resolve) => setTimeout(resolve, 400));
      await expect(args.onWindowChange).toHaveBeenCalledTimes(before + 1);

      const [settled] = onWindowChange.mock.calls.at(-1)!;

      await expect(settled.to - settled.from).toBeLessThan(WINDOW.to - WINDOW.from);
    });

    await step("a horizontal scroll pans the window and leaves the playhead", async () => {
      const [zoomed] = onWindowChange.mock.calls.at(-1)!;
      const commits = onCommit.mock.calls.length;

      for (let i = 0; i < 8; i++) {
        track.dispatchEvent(
          new WheelEvent("wheel", { deltaX: -40, bubbles: true, cancelable: true }),
        );
        await new Promise((resolve) => setTimeout(resolve, 20));
      }

      await waitFor(() =>
        expect(onWindowChange.mock.calls.at(-1)![0].from).toBeLessThan(zoomed.from),
      );

      const [panned] = onWindowChange.mock.calls.at(-1)!;

      await expect(panned.to - panned.from).toBeCloseTo(zoomed.to - zoomed.from, -1);
      await expect(args.onCommit).toHaveBeenCalledTimes(commits);
    });

    await step("Space plays and pauses, and Enter presses nothing", async () => {
      const commits = onCommit.mock.calls.length;

      track.focus();
      await userEvent.keyboard(" ");
      await expect(args.onTogglePlay).toHaveBeenCalledTimes(1);
      await userEvent.keyboard("{Enter}");
      await new Promise((resolve) => setTimeout(resolve, 300));
      await expect(onCommit.mock.calls.length).toBe(commits);
    });

    await step("a press on the track focuses its slider", async () => {
      track.blur();
      await drag(along(track, 0.6), along(track, 0.5), { steps: 2, delay: 30 });
      await expect(track).toHaveFocus();
    });

    await step("a right or middle press leaves focus where it was", async () => {
      track.blur();
      const coords = along(track, 0.4);
      const target = document.elementFromPoint(coords.clientX, coords.clientY)!;

      await userEvent.pointer({ keys: "[MouseRight]", target, coords });
      await userEvent.pointer({ keys: "[MouseMiddle]", target, coords });
      await expect(track).not.toHaveFocus();
    });
  },
};

export const StepsFromAControlInTheTrack: Story = {
  args: {
    children: (
      <>
        <TimeTrackAxis />
        <TimeTrackContent>
          <View
            testID="track-control"
            focusable
            role="group"
            aria-label="Rows"
            className="flex-1"
          />
        </TimeTrackContent>
      </>
    ),
  },
  play: async ({ args, canvas }) => {
    const control = canvas.getByTestId("track-control");
    const commits = onCommit.mock.calls.length;

    control.focus();
    await userEvent.keyboard("{Home}");
    await new Promise((resolve) => setTimeout(resolve, 300));
    await expect(onCommit.mock.calls.length, "the control keeps its other keys").toBe(commits);

    await userEvent.keyboard("{ArrowRight}");
    await waitFor(() =>
      expect(args.onCommit).toHaveBeenLastCalledWith({ at: VALUE + STEP, point: null }),
    );
    await userEvent.keyboard("{ArrowLeft}");
    await waitFor(() =>
      expect(args.onCommit).toHaveBeenLastCalledWith({ at: VALUE - STEP, point: null }),
    );
    await expect(control).toHaveFocus();
  },
};

const scrubbedValue = makeMutable<number | null>(VALUE);

const playheadX = (root: HTMLElement) => {
  const head = [...root.querySelectorAll("div")].find((div) => {
    const style = getComputedStyle(div);

    return style.width === "2px" && style.position === "absolute" && div.offsetHeight > 40;
  });

  if (!head) throw new Error("no playhead");

  const rect = head.getBoundingClientRect();

  return rect.left + rect.width / 2;
};

export const HoldsTheLineWhereADragLetGo: Story = {
  args: {
    value: scrubbedValue,
    onScrub: fn((at: number) => scrubbedValue.set(at)),
  },
  play: async ({ canvas, canvasElement }) => {
    scrubbedValue.set(VALUE);
    const track = canvas.getByRole("slider", { name: "Recording" });
    const ratio = (VALUE - WINDOW.from) / (WINDOW.to - WINDOW.from);
    await waitFor(() =>
      expect(playheadX(canvasElement)).toBeCloseTo(along(track, ratio).clientX, -0.5),
    );

    const target = document.elementFromPoint(along(track, 0.3).clientX, along(track, 0.3).clientY)!;
    const to = along(track, 0.7);

    // sends the last move and the release within one frame, as a device whose JS runs behind does
    await userEvent.setup({ delay: null }).pointer([
      { target, coords: along(track, 0.3), keys: "[MouseLeft>]" },
      { target, coords: along(track, 0.4) },
      { target, coords: along(track, 0.55) },
      { target, coords: to },
      { target, coords: to, keys: "[/MouseLeft]" },
    ]);

    await expect(playheadX(canvasElement)).toBeCloseTo(to.clientX, -0.5);
  },
};

export const Following: Story = {
  args: {
    follow: true,
    value: makeMutable<number | null>(null),
    children: (
      <>
        <TimeTrackAxis />
        {content}
        <TimeTrackPlayhead />
        <TimeTrackLiveEdge />
      </>
    ),
  },
};
