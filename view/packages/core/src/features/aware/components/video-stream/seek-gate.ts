// Seeks of a replayed stream while the scrubber is dragged: every seek
// restarts the replayed video at a keyframe, so a drag sends at most one
// every intervalMs, always the newest; once the drag ends the exact instant
// is sent at once.

export type SeekGate<T> = {
  push(want: T, scrubbing: boolean): void;
  dispose(): void;
};

export type SeekGateDeps = {
  intervalMs?: number;
  now?: () => number;
  setTimer?: (fn: () => void, ms: number) => ReturnType<typeof setTimeout>;
  clearTimer?: (t: ReturnType<typeof setTimeout>) => void;
};

export const SCRUB_SEEK_INTERVAL_MS = 250;

export function createSeekGate<T>(send: (want: T) => void, deps: SeekGateDeps = {}): SeekGate<T> {
  const intervalMs = deps.intervalMs ?? SCRUB_SEEK_INTERVAL_MS;
  const now = deps.now ?? Date.now;
  const setTimer = deps.setTimer ?? ((fn, ms) => setTimeout(fn, ms));
  const clearTimer = deps.clearTimer ?? ((t) => clearTimeout(t));

  let lastSent = -Infinity;
  let pending: { want: T } | null = null;
  let timer: ReturnType<typeof setTimeout> | null = null;

  const cancel = () => {
    if (timer !== null) clearTimer(timer);
    timer = null;
  };
  const fire = (want: T) => {
    cancel();
    pending = null;
    lastSent = now();
    send(want);
  };

  return {
    push(want, scrubbing) {
      if (!scrubbing) {
        fire(want);
        return;
      }
      const wait = lastSent + intervalMs - now();
      if (wait <= 0) {
        fire(want);
        return;
      }
      pending = { want };
      timer ??= setTimer(() => {
        timer = null;
        if (pending) fire(pending.want);
      }, wait);
    },
    dispose() {
      cancel();
      pending = null;
    },
  };
}
