import { create } from "@bufbuild/protobuf";
import {
  EntityChangeResponseSchema,
  EntitySchema,
  PolarOffsetSchema,
  PoseComponentSchema,
  TargetPoseComponentSchema,
} from "@projectqai/proto/world";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

vi.mock("./world-client", () => ({ worldClient: { push: vi.fn() } }));

import { useEntityStore } from "../../features/aware/store/entity-store";
import { diffHistory } from "../../features/aware/utils/history-frame";
import { panCamera } from "./use-camera-pan";
import { worldClient } from "./world-client";

const FOCAL_POINT_ID = "camera-7.focal";

function polar(azimuth: number) {
  return create(PolarOffsetSchema, { azimuth, elevation: 12, range: 850 });
}

function seedFocalPoint(aim: { targetAzimuth?: number; poseAzimuth: number }) {
  const entity = create(EntitySchema, {
    id: FOCAL_POINT_ID,
    pose: create(PoseComponentSchema, {
      offset: { case: "polar", value: polar(aim.poseAzimuth) },
    }),
    ...(aim.targetAzimuth !== undefined && {
      targetPose: create(TargetPoseComponentSchema, {
        offset: { case: "polar", value: polar(aim.targetAzimuth) },
      }),
    }),
  });

  useEntityStore.setState({ entities: new Map([[entity.id, entity]]) });
}

function targetPose() {
  return useEntityStore.getState().entities.get(FOCAL_POINT_ID)?.targetPose;
}

function targetAzimuth() {
  const offset = targetPose()?.offset;

  return offset?.case === "polar" ? offset.value.azimuth : undefined;
}

function deferredPush() {
  const pending: { resolve: (accepted: boolean) => void; reject: (err: Error) => void }[] = [];
  vi.mocked(worldClient.push).mockImplementation(
    () =>
      new Promise((resolve, reject) => {
        pending.push({
          resolve: (accepted) => resolve(create(EntityChangeResponseSchema, { accepted })),
          reject,
        });
      }),
  );

  return pending;
}

describe("panCamera", () => {
  beforeEach(() => {
    vi.mocked(worldClient.push).mockReset();
    vi.spyOn(console, "warn").mockImplementation(() => {});
  });

  it("restores the previous aim when the engine rejects the push", async () => {
    seedFocalPoint({ targetAzimuth: 37, poseAzimuth: 35 });
    vi.mocked(worldClient.push).mockResolvedValue(
      create(EntityChangeResponseSchema, { accepted: false }),
    );

    await panCamera(FOCAL_POINT_ID, 0.6);

    expect(targetAzimuth()).toBeCloseTo(37);
  });

  it("removes the target again when the camera had none before", async () => {
    seedFocalPoint({ poseAzimuth: 35 });
    vi.mocked(worldClient.push).mockRejectedValue(new Error("engine unreachable"));

    await panCamera(FOCAL_POINT_ID, -0.4);

    expect(targetPose()).toBeUndefined();
  });

  it("goes back to the last confirmed aim when two quick taps both fail", async () => {
    seedFocalPoint({ targetAzimuth: 37, poseAzimuth: 35 });
    const pending = deferredPush();

    const first = panCamera(FOCAL_POINT_ID, 0.6);
    const second = panCamera(FOCAL_POINT_ID, 0.6);
    expect(targetAzimuth()).toBeCloseTo(49);

    pending[0]!.reject(new Error("engine unreachable"));
    await first;
    pending[1]!.reject(new Error("engine unreachable"));
    await second;

    expect(targetAzimuth()).toBeCloseTo(37);
  });

  it("keeps the first tap's aim when only the second tap fails", async () => {
    seedFocalPoint({ targetAzimuth: 37, poseAzimuth: 35 });
    const pending = deferredPush();

    const first = panCamera(FOCAL_POINT_ID, 0.6);
    const second = panCamera(FOCAL_POINT_ID, 0.6);

    pending[0]!.resolve(true);
    await first;
    pending[1]!.reject(new Error("engine unreachable"));
    await second;

    expect(targetAzimuth()).toBeCloseTo(43);
  });

  it("keeps an aim the engine sent while the push was pending", async () => {
    seedFocalPoint({ targetAzimuth: 37, poseAzimuth: 35 });
    const pending = deferredPush();

    const pan = panCamera(FOCAL_POINT_ID, 0.6);
    useEntityStore.getState().updateEntity(FOCAL_POINT_ID, {
      targetPose: create(TargetPoseComponentSchema, {
        offset: { case: "polar", value: polar(212) },
      }),
    });

    pending[0]!.reject(new Error("engine unreachable"));
    await pan;

    expect(targetAzimuth()).toBeCloseTo(212);
  });

  it("refuses to pan until the view is live again", async () => {
    seedFocalPoint({ targetAzimuth: 37, poseAzimuth: 35 });
    vi.mocked(worldClient.push).mockResolvedValue(
      create(EntityChangeResponseSchema, { accepted: true }),
    );

    const recorded = create(EntitySchema, {
      id: FOCAL_POINT_ID,
      targetPose: create(TargetPoseComponentSchema, {
        offset: { case: "polar", value: polar(251) },
      }),
    });

    const { entities, applyHistory, resumeLive } = useEntityStore.getState();

    applyHistory(diffHistory(entities, [recorded], Date.UTC(2026, 10, 16, 6, 5)));
    onTestFinished(resumeLive);
    await new Promise((shown) => requestAnimationFrame(shown));

    await expect(panCamera(FOCAL_POINT_ID, 0.6)).rejects.toThrow("Go live to edit");
    expect(worldClient.push).not.toHaveBeenCalled();

    resumeLive();
    await panCamera(FOCAL_POINT_ID, 0.6);

    const sent = vi.mocked(worldClient.push).mock.calls[0]?.[0].changes?.[0]?.targetPose?.offset;

    expect(sent?.case === "polar" ? sent.value.azimuth : undefined).toBeCloseTo(43);
  });
});
