/**
 * The clock's machine-readable strip: a black guard cell, CODE_BITS cells and a black guard cell,
 * as wide as the five digits' cells of the monospace font, just below them. A reader places it by
 * the leading digits, which change slowly enough to stay sharp in a camera's picture. The bits are
 * the time in steps of CODE_STEP_MS, modulo 2^CODE_BITS, Gray coded, most significant first, black
 * for 1: one bit changes per step, and a step is no shorter than a frame of a 60 Hz screen, so a
 * camera exposure across a change blurs one bit and reads one step off at most. Two clocks in one
 * camera frame, the screen's and the screen's in a video of it, are the video's latency, from
 * capture to the screen, in steps.
 */
export const CODE_BITS = 10;
export const CODE_STEP_MS = 1000 / 60;

/** the strip's cells at time t (unix ms): true is black */
export function codeCells(t: number): boolean[] {
  const n = Math.floor(t / CODE_STEP_MS) % 2 ** CODE_BITS;
  const gray = n ^ (n >> 1);
  const bits = Array.from(
    { length: CODE_BITS },
    (_, i) => ((gray >> (CODE_BITS - 1 - i)) & 1) === 1,
  );
  return [true, ...bits, true];
}
