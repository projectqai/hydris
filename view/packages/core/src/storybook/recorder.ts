import { create } from "@bufbuild/protobuf";
import { MetricSchema } from "@projectqai/proto/metrics";
import type { Entity } from "@projectqai/proto/world";

import { RECORDER_SERVICE } from "../features/aware/store/entity-store";
import { RECORDER_METRIC } from "../features/aware/utils/recorder-status";
import { ago } from "./clock";
import { entity } from "./entities";

/** recorder.service with the metrics the engine publishes on it */
export function recorderService(state: {
  bytes: number;
  budget: number;
  paused: boolean;
  dropped?: number;
}): Entity {
  const count = (id: number, value: number) =>
    create(MetricSchema, { id, val: { case: "uint64", value: BigInt(value) }, measuredAt: ago(2) });

  return entity(RECORDER_SERVICE, {
    label: "Recorder",
    metric: {
      metrics: [
        count(RECORDER_METRIC.bytes, state.bytes),
        count(RECORDER_METRIC.budget, state.budget),
        count(RECORDER_METRIC.dropped, state.dropped ?? 0),
        count(RECORDER_METRIC.paused, state.paused ? 1 : 0),
      ],
    },
  });
}
