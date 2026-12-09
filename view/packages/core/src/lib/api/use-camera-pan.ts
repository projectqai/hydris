import { create } from "@bufbuild/protobuf";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import type { Entity, TargetPoseComponent } from "@projectqai/proto/world";
import {
  EntitySchema,
  LifetimeSchema,
  PolarOffsetSchema,
  TargetPoseComponentSchema,
} from "@projectqai/proto/world";
import { useCallback } from "react";

import {
  assertShowingLive,
  getLiveEntity,
  useEntityStore,
  useLiveEntity,
} from "../../features/aware/store/entity-store";
import { nextAzimuth } from "./camera-pan-math";
import { worldClient } from "./world-client";

function aimOf(focalPoint: Entity | undefined) {
  if (focalPoint?.targetPose?.offset.case === "polar") return focalPoint.targetPose.offset.value;

  return focalPoint?.pose?.offset.case === "polar" ? focalPoint.pose.offset.value : undefined;
}

// A later tap may have built on an aim that then failed, so a rollback skips every failed aim.
const replacedByFailedAim = new WeakMap<TargetPoseComponent, TargetPoseComponent | undefined>();

function lastUnfailedAim(aim: TargetPoseComponent | undefined) {
  while (aim && replacedByFailedAim.has(aim)) aim = replacedByFailedAim.get(aim);

  return aim;
}

export async function panCamera(focalPointId: string, deltaFraction: number) {
  assertShowingLive();

  // Read at tap time and written back at once, so a quick second tap adds to the first.
  const { updateEntity } = useEntityStore.getState();
  const focalPoint = getLiveEntity(focalPointId);
  const previous = focalPoint?.targetPose;
  const polar = aimOf(focalPoint);

  if (!polar) return;

  const nextAz = nextAzimuth(polar.azimuth, deltaFraction);

  if (nextAz === null) return;

  // The driver treats missing elevation or range as 0, so echo the current ones to avoid a snap to
  // the horizon.
  const nextPolar = create(PolarOffsetSchema, {
    azimuth: nextAz,
    ...(polar.elevation !== undefined && { elevation: polar.elevation }),
    ...(polar.range !== undefined && { range: polar.range }),
  });

  const targetPose = create(TargetPoseComponentSchema, {
    offset: { case: "polar", value: nextPolar },
  });

  updateEntity(focalPointId, { targetPose });

  try {
    const response = await worldClient.push({
      changes: [
        create(EntitySchema, {
          id: focalPointId,
          targetPose,
          lifetime: create(LifetimeSchema, { from: timestampNow() }),
        }),
      ],
    });

    if (!response.accepted) throw new Error(response.debug || "Server rejected camera pan");
  } catch (err) {
    console.warn("camera pan failed", err);
    replacedByFailedAim.set(targetPose, previous);
    const shown = getLiveEntity(focalPointId)?.targetPose;

    // Leave a later tap's aim, which handles its own failure, and any aim the engine sent meanwhile.
    if (shown === targetPose) updateEntity(focalPointId, { targetPose: lastUnfailedAim(previous) });
  }
}

export function useCameraPan(camera: Entity | undefined) {
  const focalPointId = camera?.camera?.focalPoint;
  const focalPoint = useLiveEntity(focalPointId ?? "");

  const enabled = Boolean(focalPointId) && aimOf(focalPoint) !== undefined;

  const pan = useCallback(
    async (deltaFraction: number) => {
      if (!focalPointId) return;

      await panCamera(focalPointId, deltaFraction);
    },
    [focalPointId],
  );

  return { enabled, pan };
}
