import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createSeekGate } from "./seek-gate";

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

describe("seek gate", () => {
  it("sends every seek at once when not scrubbing", () => {
    const send = vi.fn();
    const gate = createSeekGate<number>(send, { intervalMs: 250 });
    gate.push(1, false);
    gate.push(2, false);
    expect(send.mock.calls).toEqual([[1], [2]]);
  });

  it("sends at most one seek per interval while scrubbing, the newest", () => {
    const send = vi.fn();
    const gate = createSeekGate<number>(send, { intervalMs: 250 });
    gate.push(1, true);
    for (let i = 2; i <= 30; i++) {
      vi.advanceTimersByTime(5);
      gate.push(i, true);
    }
    // 145 ms in: only the first is out
    expect(send.mock.calls).toEqual([[1]]);
    vi.advanceTimersByTime(105);
    expect(send.mock.calls).toEqual([[1], [30]]);
    vi.advanceTimersByTime(1000);
    expect(send).toHaveBeenCalledTimes(2);
  });

  it("sends the exact instant at once when the drag ends", () => {
    const send = vi.fn();
    const gate = createSeekGate<number>(send, { intervalMs: 250 });
    gate.push(1, true);
    gate.push(2, true);
    gate.push(3, false);
    expect(send.mock.calls).toEqual([[1], [3]]);
    vi.advanceTimersByTime(1000);
    expect(send).toHaveBeenCalledTimes(2);
  });

  it("sends nothing pending after dispose", () => {
    const send = vi.fn();
    const gate = createSeekGate<number>(send, { intervalMs: 250 });
    gate.push(1, true);
    gate.push(2, true);
    gate.dispose();
    vi.advanceTimersByTime(1000);
    expect(send.mock.calls).toEqual([[1]]);
  });
});
