export type FrameClock = {
  request: (callback: () => void) => number;
  cancel: (handle: number) => void;
};

const ANIMATION_FRAMES: FrameClock = {
  request: (callback) => requestAnimationFrame(callback),
  cancel: (handle) => cancelAnimationFrame(handle),
};

/**
 * Runs `run` at most once a frame with the newest value pushed, and never while an earlier
 * call is still in flight; values pushed meanwhile are replaced by newer ones, not queued.
 * `run` handles its own errors.
 */
export function latestPerFrame<T>(
  run: (value: T) => void | Promise<void>,
  frames: FrameClock = ANIMATION_FRAMES,
) {
  let pending: { value: T } | null = null;
  let frame: number | null = null;
  let inFlight = false;

  const ask = () => {
    if (pending && frame === null && !inFlight) frame = frames.request(tick);
  };

  const settle = () => {
    inFlight = false;
    ask();
  };

  const tick = () => {
    frame = null;

    if (!pending) return;

    const { value } = pending;
    pending = null;
    inFlight = true;

    try {
      void Promise.resolve(run(value)).finally(settle);
    } catch (error) {
      settle();
      throw error;
    }
  };

  return {
    push(value: T) {
      pending = { value };
      ask();
    },
    cancel() {
      pending = null;

      if (frame !== null) frames.cancel(frame);

      frame = null;
    },
    /** Runs the pending value now rather than on the next frame, unless a call is in flight. */
    flush() {
      if (inFlight) return;

      if (frame !== null) frames.cancel(frame);

      tick();
    },
  };
}
