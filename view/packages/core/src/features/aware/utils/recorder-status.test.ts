import { create } from "@bufbuild/protobuf";
import { type Entity, EntitySchema } from "@projectqai/proto/world";
import { describe, expect, it } from "vitest";

import { RECORDER_METRIC, recorderStatus } from "./recorder-status";

const recorder = (metrics: { id: number; val: { case: "uint64"; value: bigint } }[]): Entity =>
  create(EntitySchema, { id: "recorder.service", metric: { metrics } });

describe("recorderStatus", () => {
  it("reads storage, drops and paused from recorder.service's metrics", () => {
    const st = recorderStatus(
      recorder([
        { id: RECORDER_METRIC.bytes, val: { case: "uint64", value: 451n * 2n ** 20n } },
        { id: RECORDER_METRIC.budget, val: { case: "uint64", value: 4n * 2n ** 30n } },
        { id: RECORDER_METRIC.dropped, val: { case: "uint64", value: 7n } },
        { id: RECORDER_METRIC.paused, val: { case: "uint64", value: 1n } },
      ]),
    );

    expect(st).toEqual({ bytes: 451 * 2 ** 20, budget: 4 * 2 ** 30, dropped: 7, paused: true });
  });

  it("is null without the entity or its storage metrics", () => {
    expect(recorderStatus(null)).toBeNull();
    expect(recorderStatus(recorder([]))).toBeNull();
  });

  it("is recording when paused is 0 or missing", () => {
    const st = recorderStatus(
      recorder([
        { id: RECORDER_METRIC.bytes, val: { case: "uint64", value: 1n } },
        { id: RECORDER_METRIC.budget, val: { case: "uint64", value: 2n } },
      ]),
    );

    expect(st?.paused).toBe(false);
    expect(st?.dropped).toBe(0);
  });
});
