import { format } from "date-fns";

import type { TimeWindow } from "./time-window";

export type TimeTick = { at: number; label: string };

const SECOND = 1_000;
const MINUTE = 60 * SECOND;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;
const WEEK = 7 * DAY;

// each step below a day divides a day, so its ticks fall on the same clock times every day
const CLOCK_STEPS = [
  15 * SECOND,
  30 * SECOND,
  MINUTE,
  2 * MINUTE,
  5 * MINUTE,
  10 * MINUTE,
  15 * MINUTE,
  30 * MINUTE,
  HOUR,
  2 * HOUR,
  3 * HOUR,
  6 * HOUR,
  12 * HOUR,
];

// each divides a year, so its ticks fall on the same months every year
const MONTH_STEPS = [1, 3, 6];

const YEAR_STEPS = [1, 2, 5];

type Step = {
  /** the shortest time between two of its ticks, which keeps labels apart */
  shortest: number;
  ticks: (window: TimeWindow) => number[];
  pattern: string;
};

const MIN_LABEL_GAP_PX = 72;

// 1970-01-05, the first Monday after the epoch, counted in days from it
const FIRST_MONDAY = 4;

const msSinceMidnight = (date: Date) =>
  ((date.getHours() * 60 + date.getMinutes()) * 60 + date.getSeconds()) * SECOND +
  date.getMilliseconds();

/** Local clock times on the step, by wall clock, so a change of clocks does not shift them. */
function clockTicks({ from, to }: TimeWindow, step: number): number[] {
  const start = new Date(from);
  const year = start.getFullYear();
  const month = start.getMonth();
  const date = start.getDate();
  const ats: number[] = [];

  for (let k = Math.ceil(msSinceMidnight(start) / step); ; k++) {
    const tick = new Date(year, month, date, 0, 0, 0, k * step);
    const at = tick.getTime();

    if (at > to) break;

    // a clock time the clocks skip comes back as the hour after it, off the step; a repeated
    // one comes back as its first occurrence, which can be before the window
    if (at >= from && msSinceMidnight(tick) % step === 0) ats.push(at);
  }

  return ats;
}

/** Local midnights every `days` days; steps of a week or more start on Mondays. */
function calendarTicks({ from, to }: TimeWindow, days: number): number[] {
  const start = new Date(from);
  const year = start.getFullYear();
  const month = start.getMonth();
  const date = start.getDate();
  const today = Date.UTC(year, month, date) / DAY - FIRST_MONDAY;
  const ats: number[] = [];

  for (let day = Math.ceil(today / days) * days; ; day += days) {
    const at = new Date(year, month, date + day - today).getTime();

    if (at > to) break;

    if (at >= from) ats.push(at);
  }

  return ats;
}

/** Local midnight on the first of every `months`th month, counted from January. */
function monthTicks({ from, to }: TimeWindow, months: number): number[] {
  const start = new Date(from);
  const ats: number[] = [];

  for (
    let month = Math.ceil((start.getFullYear() * 12 + start.getMonth()) / months) * months;
    ;
    month += months
  ) {
    const at = new Date(Math.floor(month / 12), month % 12, 1).getTime();

    if (at > to) break;

    if (at >= from) ats.push(at);
  }

  return ats;
}

const STEPS: Step[] = [
  ...CLOCK_STEPS.map((ms) => ({
    shortest: ms,
    ticks: (window: TimeWindow) => clockTicks(window, ms),
    pattern: ms < MINUTE ? "HH:mm:ss" : "HH:mm",
  })),
  { shortest: DAY, ticks: (window) => calendarTicks(window, 1), pattern: "d MMM" },
  { shortest: WEEK, ticks: (window) => calendarTicks(window, 7), pattern: "d MMM" },
  ...MONTH_STEPS.map((months) => ({
    shortest: months * 28 * DAY,
    ticks: (window: TimeWindow) => monthTicks(window, months),
    pattern: "MMM yyyy",
  })),
];

/** Every 1, 2 or 5 years times a power of ten, the fewest that keep labels `minGapPx` apart. */
function yearStep(pxPerMs: number, minGapPx: number): Step {
  for (let scale = 1; ; scale *= 10) {
    for (const years of YEAR_STEPS) {
      const shortest = years * scale * 365 * DAY;

      if (shortest * pxPerMs >= minGapPx) {
        return {
          shortest,
          ticks: (window) => monthTicks(window, 12 * years * scale),
          pattern: "yyyy",
        };
      }
    }
  }
}

/**
 * Labelled ticks for a time axis `width` px wide: the finest step whose labels stay at least
 * `minGapPx` apart, on the local clock and calendar.
 */
export function timeTicks(window: TimeWindow, width: number, minGapPx = MIN_LABEL_GAP_PX) {
  const span = window.to - window.from;

  if (!(width > 0) || !(span > 0)) return [];

  const pxPerMs = width / span;

  const step = STEPS.find((s) => s.shortest * pxPerMs >= minGapPx) ?? yearStep(pxPerMs, minGapPx);

  const ticks: TimeTick[] = [];

  for (const at of step.ticks(window)) {
    const last = ticks[ticks.length - 1];

    // a change of clocks can shorten the time between two labels
    if (last && (at - last.at) * pxPerMs < minGapPx) continue;

    ticks.push({ at, label: format(at, step.pattern) });
  }

  return ticks;
}
