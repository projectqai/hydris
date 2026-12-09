import { afterEach, describe, expect, it } from "vitest";

import { timeTicks } from "./time-ticks";

const MINUTE = 60_000;
const HOUR = 60 * MINUTE;
const DAY = 24 * HOUR;

const machineZone = process.env.TZ;

// Node rereads the zone whenever TZ is assigned
function inZone(zone: string) {
  process.env.TZ = zone;
}

afterEach(() => {
  if (machineZone === undefined) delete process.env.TZ;
  else process.env.TZ = machineZone;
});

const gapsPx = (ats: number[], window: { from: number; to: number }, width: number) =>
  ats.slice(1).map((at, i) => ((at - ats[i]!) / (window.to - window.from)) * width);

describe("timeTicks", () => {
  it("puts hour labels on the local hour where the zone is half an hour off", () => {
    inZone("Asia/Kolkata");

    // 14:17:13 to 20:17:13 local
    const from = Date.UTC(2025, 10, 16, 8, 47, 13);
    const window = { from, to: from + 6 * HOUR };
    const ticks = timeTicks(window, 600);

    expect(ticks.map((tick) => tick.label)).toEqual([
      "15:00",
      "16:00",
      "17:00",
      "18:00",
      "19:00",
      "20:00",
    ]);
    expect(ticks[0]!.at).toBe(Date.UTC(2025, 10, 16, 9, 30));
  });

  it("uses the finest step whose labels stay 72 px apart", () => {
    inZone("Europe/Berlin");

    const from = Date.UTC(2025, 10, 16, 9, 3, 41);
    const window = { from, to: from + 17 * MINUTE };
    const ticks = timeTicks(window, 1_000);

    expect(ticks.map((tick) => tick.label)).toEqual([
      "10:04",
      "10:06",
      "10:08",
      "10:10",
      "10:12",
      "10:14",
      "10:16",
      "10:18",
      "10:20",
    ]);
  });

  it("labels seconds when the step is under a minute", () => {
    inZone("Europe/Berlin");

    const from = Date.UTC(2025, 10, 16, 9, 3, 41, 250);
    const ticks = timeTicks({ from, to: from + 61_000 }, 330);

    expect(ticks.map((tick) => tick.label)).toEqual([
      "10:03:45",
      "10:04:00",
      "10:04:15",
      "10:04:30",
    ]);
  });

  it("follows the local clock through the night the clocks go back", () => {
    inZone("Europe/Berlin");

    // 00:20 summer time, six hours of real time
    const from = Date.UTC(2025, 9, 25, 22, 20);
    const window = { from, to: from + 6 * HOUR };
    const ticks = timeTicks(window, 450);

    expect(ticks.map((tick) => tick.label)).toEqual(["01:00", "02:00", "03:00", "04:00", "05:00"]);
    expect(ticks[2]!.at).toBe(Date.UTC(2025, 9, 26, 2));
    const ats = ticks.map((tick) => tick.at);

    expect(Math.min(...gapsPx(ats, window, 450))).toBeGreaterThanOrEqual(72);
  });

  it("leaves out the hour the clocks skip instead of labelling the hour after it", () => {
    inZone("Europe/Berlin");

    // 23:30 winter time, eight hours of real time
    const from = Date.UTC(2025, 2, 29, 22, 30);
    const ticks = timeTicks({ from, to: from + 8 * HOUR }, 300);

    expect(ticks.map((tick) => tick.label)).toEqual(["00:00", "04:00", "06:00", "08:00"]);
  });

  it("drops a label the change to summer time brings closer than 72 px", () => {
    inZone("Europe/Berlin");

    // 22:10 winter time, fifteen hours of real time
    const from = Date.UTC(2025, 2, 29, 21, 10);
    const ticks = timeTicks({ from, to: from + 15 * HOUR }, 400);

    expect(ticks.map((tick) => tick.label)).toEqual(["00:00", "06:00", "09:00", "12:00"]);
  });

  it("puts day labels on local midnight on both sides of the change to summer time", () => {
    inZone("Europe/Berlin");

    const from = Date.UTC(2025, 2, 27, 9, 0);
    const ticks = timeTicks({ from, to: from + 6.5 * DAY }, 700);

    expect(ticks.map((tick) => tick.label)).toEqual([
      "28 Mar",
      "29 Mar",
      "30 Mar",
      "31 Mar",
      "1 Apr",
      "2 Apr",
    ]);
    expect(ticks[0]!.at).toBe(Date.UTC(2025, 2, 27, 23));
    expect(ticks[3]!.at).toBe(Date.UTC(2025, 2, 30, 22));
  });

  it("puts week labels on Mondays", () => {
    inZone("Europe/Berlin");

    // a Wednesday afternoon, fifty days
    const from = Date.UTC(2025, 10, 5, 12);
    const ticks = timeTicks({ from, to: from + 50 * DAY }, 600);

    expect(ticks.map((tick) => tick.label)).toEqual([
      "10 Nov",
      "17 Nov",
      "24 Nov",
      "1 Dec",
      "8 Dec",
      "15 Dec",
      "22 Dec",
    ]);
  });

  it("puts month labels on the first of the month, with the year", () => {
    inZone("Europe/Berlin");

    // ten months from a Monday in summer time, so quarters and not weeks
    const from = Date.UTC(2024, 7, 19, 6);
    const ticks = timeTicks({ from, to: from + 304 * DAY }, 600);

    expect(ticks.map((tick) => tick.label)).toEqual(["Oct 2024", "Jan 2025", "Apr 2025"]);
    expect(ticks.map((tick) => tick.at)).toEqual([
      Date.UTC(2024, 8, 30, 22),
      Date.UTC(2024, 11, 31, 23),
      Date.UTC(2025, 2, 31, 22),
    ]);
  });

  it("puts year labels on the first of January", () => {
    inZone("Europe/Berlin");

    // nine years and a quarter, so every second year
    const from = Date.UTC(2016, 4, 3, 15);
    const ticks = timeTicks({ from, to: from + 3_397 * DAY }, 600);

    expect(ticks.map((tick) => tick.label)).toEqual(["2018", "2020", "2022", "2024"]);
    expect(ticks[0]!.at).toBe(Date.UTC(2017, 11, 31, 23));
  });

  it("keeps labels 72 px apart over spans longer than the largest step allows", () => {
    inZone("Europe/Berlin");

    const from = Date.UTC(2024, 7, 19, 6);
    const window = { from, to: from + 400 * DAY };
    const ats = timeTicks(window, 300).map((tick) => tick.at);

    expect(ats.length).toBeGreaterThan(1);
    expect(Math.min(...gapsPx(ats, window, 300))).toBeGreaterThanOrEqual(72);
  });

  it("has no ticks without a width or a span", () => {
    const from = Date.UTC(2025, 10, 16, 9);

    expect(timeTicks({ from, to: from + HOUR }, 0)).toEqual([]);
    expect(timeTicks({ from, to: from }, 600)).toEqual([]);
  });
});
