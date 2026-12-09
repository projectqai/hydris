import { describe, expect, it } from "vitest";

import { latestPerFrame } from "./latest-per-frame";

function frameClock() {
  const waiting = new Map<number, () => void>();
  let next = 1;

  return {
    clock: {
      request: (callback: () => void) => {
        waiting.set(next, callback);

        return next++;
      },
      cancel: (handle: number) => {
        waiting.delete(handle);
      },
    },
    waiting: () => waiting.size,
    frame: () => {
      const due = [...waiting.values()];
      waiting.clear();

      for (const callback of due) callback();
    },
  };
}

function deferred() {
  let resolve!: () => void;
  const promise = new Promise<void>((done) => (resolve = done));

  return { promise, resolve };
}

const settled = () => new Promise((done) => setTimeout(done, 0));

describe("latestPerFrame", () => {
  it("runs once on the next frame with the newest value", () => {
    const { clock, frame } = frameClock();
    const calls: number[] = [];
    const seek = latestPerFrame((at: number) => void calls.push(at), clock);

    seek.push(1_000);
    seek.push(4_000);
    seek.push(2_500);

    expect(calls).toEqual([]);

    frame();

    expect(calls).toEqual([2_500]);
  });

  it("asks for no frame while nothing is pending", async () => {
    const { clock, frame, waiting } = frameClock();
    const seek = latestPerFrame(() => {}, clock);

    expect(waiting()).toBe(0);

    seek.push(1_000);
    frame();
    await settled();

    expect(waiting()).toBe(0);
  });

  it("waits for the call in flight, then runs only the newest value on a later frame", async () => {
    const { clock, frame } = frameClock();
    const calls: number[] = [];
    const reply = deferred();

    const seek = latestPerFrame((at: number) => {
      calls.push(at);

      return reply.promise;
    }, clock);

    seek.push(1_000);
    frame();
    seek.push(4_000);
    seek.push(2_500);
    frame();
    frame();

    expect(calls).toEqual([1_000]);

    reply.resolve();
    await settled();

    expect(calls).toEqual([1_000]);

    frame();

    expect(calls).toEqual([1_000, 2_500]);
  });

  it("drops the pending value on cancel and takes new ones after it", async () => {
    const { clock, frame } = frameClock();
    const calls: number[] = [];
    const reply = deferred();

    const seek = latestPerFrame((at: number) => {
      calls.push(at);

      return reply.promise;
    }, clock);

    seek.push(1_000);
    frame();
    seek.push(4_000);
    seek.cancel();
    reply.resolve();
    await settled();
    frame();

    expect(calls).toEqual([1_000]);

    seek.push(7_000);
    frame();

    expect(calls).toEqual([1_000, 7_000]);
  });

  it("takes new values after a call throws", () => {
    const { clock, frame } = frameClock();
    const calls: number[] = [];

    const seek = latestPerFrame((at: number) => {
      calls.push(at);

      if (at < 0) throw new Error("refused");
    }, clock);

    seek.push(-1_000);

    expect(frame).toThrow("refused");

    seek.push(3_000);
    frame();

    expect(calls).toEqual([-1_000, 3_000]);
  });

  it("runs the pending value at once on flush, and not again on the frame", () => {
    const { clock, frame, waiting } = frameClock();
    const calls: number[] = [];
    const seek = latestPerFrame((at: number) => void calls.push(at), clock);

    seek.push(1_000);
    seek.push(6_250);
    seek.flush();

    expect(calls).toEqual([6_250]);
    expect(waiting()).toBe(0);

    frame();
    seek.flush();

    expect(calls).toEqual([6_250]);
  });

  it("gives back a frame already asked for on cancel", () => {
    const { clock, waiting } = frameClock();
    const seek = latestPerFrame(() => {}, clock);

    seek.push(1_000);
    seek.cancel();

    expect(waiting()).toBe(0);
  });
});
