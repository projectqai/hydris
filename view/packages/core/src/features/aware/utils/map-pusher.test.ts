import type { WireDelta } from "@hydris/map-engine/engine/map-delta";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createMapPusher } from "./map-pusher";

function delta(ids: string[]): WireDelta {
  return {
    geoChanged: false,
    entities: ids.map((id) => ({ id, affiliation: "unknown" })),
    removed: [],
  };
}

function setup() {
  const sent: WireDelta[] = [];
  const seqs: number[] = [];
  const builds: WireDelta[][] = [];

  const pusher = createMapPusher({
    send: (d, seq) => {
      sent.push(d);
      seqs.push(seq);
    },
    build: () => (builds.shift() ?? [])[Symbol.iterator](),
  });

  const drawLast = () => pusher.drawn(seqs.at(-1)!);

  return { pusher, sent, builds, drawLast };
}

beforeEach(() => vi.useFakeTimers());

afterEach(() => vi.useRealTimers());

describe("map pusher", () => {
  it("holds changes while the map draws, then sends them as one delta", () => {
    const { pusher, sent, builds, drawLast } = setup();
    builds.push([delta(["a"])], [delta(["b", "c"])]);

    pusher.changed();
    pusher.changed();
    pusher.changed();

    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a"]);

    drawLast();

    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a", "b"]);

    drawLast();
    pusher.changed();

    expect(sent).toHaveLength(2);
  });

  it("ignores a drawn signal that does not belong to the delta in flight", () => {
    const { pusher, sent, builds, drawLast } = setup();
    builds.push([delta(["a"]), delta(["b"])]);

    pusher.drawn(1);
    pusher.changed();
    pusher.drawn(0);
    pusher.drawn(2);

    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a"]);

    drawLast();

    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a", "b"]);
  });

  it("moves on when the map never confirms, waiting longer each time it stays silent", () => {
    const { pusher, sent, builds, drawLast } = setup();
    builds.push([delta(["a"])], [delta(["b"])], [delta(["c"])], [delta(["d"])], [delta(["e"])]);

    const silentWait = () => {
      const start = Date.now();
      vi.advanceTimersToNextTimer();

      return Date.now() - start;
    };

    pusher.changed();
    pusher.changed();
    const firstWait = silentWait();

    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a", "b"]);

    pusher.changed();

    expect(silentWait()).toBeGreaterThan(firstWait);
    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a", "b", "c"]);

    drawLast();
    pusher.changed();
    pusher.changed();

    expect(silentWait()).toBe(firstWait);
    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a", "b", "c", "d", "e"]);
  });

  it("waits the first, short time again after the map confirms and the pusher goes idle", () => {
    const { pusher, sent, builds, drawLast } = setup();
    builds.push([delta(["a"])], [delta(["b"])], [delta(["c"])], [delta(["d"])]);

    const silentWait = () => {
      const start = Date.now();
      vi.advanceTimersToNextTimer();

      return Date.now() - start;
    };

    pusher.changed();
    pusher.changed();
    const firstWait = silentWait();

    drawLast();
    vi.advanceTimersByTime(60_000);
    pusher.changed();
    pusher.changed();

    expect(silentWait()).toBe(firstWait);
    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a", "b", "c", "d"]);
  });

  it("keeps pushing after a send throws", () => {
    let attempts = 0;
    const sent: WireDelta[] = [];

    const pusher = createMapPusher({
      send: (d) => {
        attempts++;

        if (attempts === 1) throw new Error("bridge gone");

        sent.push(d);
      },
      build: () => [delta(["a"])][Symbol.iterator](),
    });

    expect(() => pusher.changed()).toThrow("bridge gone");

    pusher.changed();
    vi.advanceTimersByTime(10_000);

    expect(sent).not.toHaveLength(0);
  });

  it("does nothing after it is stopped", () => {
    const { pusher, sent, builds, drawLast } = setup();
    builds.push([delta(["a"])], [delta(["b"])]);

    pusher.changed();
    pusher.changed();
    pusher.stop();
    vi.advanceTimersByTime(5000);
    drawLast();

    expect(sent.map((d) => d.entities[0]!.id)).toEqual(["a"]);
  });
});
