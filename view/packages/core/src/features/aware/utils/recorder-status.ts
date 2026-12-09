import type { Entity } from "@projectqai/proto/world";

/** Metric ids of recorder.service, as the engine publishes them. */
export const RECORDER_METRIC = {
  bytes: 1,
  budget: 2,
  used: 3,
  dropped: 4,
  paused: 5,
  recordings: 6,
} as const;

export type RecorderStatus = {
  /** storage used and the budget it is kept within (bytes) */
  bytes: number;
  budget: number;
  /** records lost since start */
  dropped: number;
  /** recording is stopped (recorder.stop) */
  paused: boolean;
};

/**
 * The recorder's state, from the metrics the engine publishes on recorder.service; null while it
 * has none (history disabled, or not yet published).
 */
export function recorderStatus(entity: Entity | null | undefined): RecorderStatus | null {
  const metrics = entity?.metric?.metrics ?? [];

  const num = (id: number) => {
    const m = metrics.find((x) => x.id === id);

    if (!m) return undefined;

    switch (m.val.case) {
      case "uint64":
      case "sint64":
        return Number(m.val.value);
      case "double":
      case "float":
        return m.val.value;
      default:
        return undefined;
    }
  };

  const bytes = num(RECORDER_METRIC.bytes);
  const budget = num(RECORDER_METRIC.budget);

  if (bytes === undefined || budget === undefined) return null;

  return {
    bytes,
    budget,
    dropped: num(RECORDER_METRIC.dropped) ?? 0,
    paused: (num(RECORDER_METRIC.paused) ?? 0) !== 0,
  };
}
