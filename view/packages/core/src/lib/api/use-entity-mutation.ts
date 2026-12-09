import { clone, create, type JsonObject } from "@bufbuild/protobuf";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import type { MapPath } from "@hydris/map-engine/geometry/rendered-paths";
import type { EditKind, PathPoint } from "@hydris/map-engine/types";
import { EntityComponent } from "@projectqai/proto/components";
import { MetricComponentSchema } from "@projectqai/proto/metrics";
import type { Entity } from "@projectqai/proto/world";
import {
  ChannelSchema,
  ConfigurationComponentSchema,
  ControllerSchema,
  DeviceComponentSchema,
  EntitySchema,
  GeoSpatialComponentSchema,
  LifetimeSchema,
  RoutingSchema,
} from "@projectqai/proto/world";
import { getRandomValues } from "expo-crypto";
import { useState } from "react";

import {
  assertLive,
  assertShowingLive,
  getLiveEntity,
  useEntityStore,
} from "../../features/aware/store/entity-store";
import { hasEnoughPoints, TOOL } from "../../features/aware/utils/map-paths";
import { CONTROLLER_ID } from "./controller-id";
import { worldClient } from "./world-client";
import { writeDrawing, writeMetrics } from "./write-drawing";

function randomHex8(): string {
  const bytes = new Uint8Array(4);
  getRandomValues(bytes);

  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}

// removing the config restarts its version, but the controller still reports the last one it applied
export function nextConfigVersion(entity: Entity | undefined): bigint {
  const stored = entity?.config?.version ?? 0n;
  const applied = entity?.configurable?.appliedVersion ?? 0n;

  return (stored > applied ? stored : applied) + 1n;
}

type Drawing = Pick<Entity, "shape" | "metric">;

const replacedByFailedDrawing = new WeakMap<NonNullable<Entity["shape"]>, Drawing>();
const replacedByFailedGeo = new WeakMap<NonNullable<Entity["geo"]>, Entity["geo"]>();

function lastUnfailedDrawing(drawing: Drawing): Drawing {
  const earlier = drawing.shape && replacedByFailedDrawing.get(drawing.shape);

  return earlier ? lastUnfailedDrawing(earlier) : drawing;
}

function lastUnfailedGeo(geo: Entity["geo"]) {
  while (geo && replacedByFailedGeo.has(geo)) geo = replacedByFailedGeo.get(geo);

  return geo;
}

// The operator may have rewound since the write, and the rollback belongs to the live world.
function stillLive<K extends "shape" | "geo">(entityId: string, key: K, component: Entity[K]) {
  return getLiveEntity(entityId)?.[key] === component;
}

export async function updateDrawing(
  entity: Entity,
  kind: EditKind,
  points: readonly PathPoint[],
  rings?: number,
  radiusM?: number,
): Promise<void> {
  assertShowingLive();
  assertLive(entity);

  if (kind === "range" && points.length < 2) {
    throw new Error("A range and bearing needs at least two points");
  }

  const { entities, updateEntity } = useEntityStore.getState();
  const shown = entities.get(entity.id);
  const previous: Drawing = { shape: shown?.shape, metric: shown?.metric };
  const shapeComponent = writeDrawing(kind, points, rings, radiusM);
  const metricComponent = writeMetrics(kind, points, rings, radiusM);
  updateEntity(entity.id, { shape: shapeComponent, metric: metricComponent });

  try {
    const lifetime = create(LifetimeSchema, { from: timestampNow() });

    const changes = [
      create(EntitySchema, {
        id: entity.id,
        shape: shapeComponent,
        metric: metricComponent,
        lifetime,
      }),
    ];

    if (metricComponent === undefined && entity.metric !== undefined) {
      // The separate permanent shape update keeps the entity alive when metrics expire.
      changes.push(
        create(EntitySchema, {
          id: entity.id,
          metric: create(MetricComponentSchema),
          lifetime: create(LifetimeSchema, { from: lifetime.from, until: lifetime.from }),
        }),
      );
    }

    const response = await worldClient.push({ changes });

    if (!response.accepted) {
      throw new Error(response.debug || "Server rejected update");
    }
  } catch (err) {
    replacedByFailedDrawing.set(shapeComponent, previous);

    if (stillLive(entity.id, "shape", shapeComponent)) {
      updateEntity(entity.id, lastUnfailedDrawing(previous));
    }

    throw err;
  }
}

export async function pushPath(path: MapPath): Promise<string> {
  assertShowingLive();

  if (!hasEnoughPoints(path)) throw new Error(`${TOOL[path.kind].label} is missing points`);

  const shape = writeDrawing(path.kind, path.points, path.rings, path.radiusM);
  const metric = writeMetrics(path.kind, path.points, path.rings, path.radiusM);
  const { nodeId } = await worldClient.getLocalNode({});
  const id = `hydris.${TOOL[path.kind].idPrefix}.${nodeId}.${randomHex8()}`;

  const response = await worldClient.push({
    changes: [
      create(EntitySchema, {
        id,
        label: TOOL[path.kind].label,
        controller: create(ControllerSchema, { id: CONTROLLER_ID }),
        shape,
        metric,
        routing: create(RoutingSchema, { channels: [create(ChannelSchema, {})] }),
        lifetime: create(LifetimeSchema, { from: timestampNow() }),
      }),
    ],
  });

  if (!response.accepted) {
    throw new Error(response.debug || `Server rejected ${TOOL[path.kind].label}`);
  }

  return id;
}

export async function updateLocation(
  entity: Entity,
  geo: { latitude: number; longitude: number; altitude?: number },
): Promise<void> {
  assertShowingLive();
  assertLive(entity);

  const { entities, updateEntity } = useEntityStore.getState();
  const previousGeo = entities.get(entity.id)?.geo;

  const geoComponent = create(GeoSpatialComponentSchema, {
    ...entity.geo,
    latitude: geo.latitude,
    longitude: geo.longitude,
    ...(geo.altitude !== undefined && { altitude: geo.altitude }),
  });

  updateEntity(entity.id, { geo: geoComponent });

  try {
    const response = await worldClient.push({
      changes: [
        create(EntitySchema, {
          id: entity.id,
          geo: geoComponent,
          lifetime: create(LifetimeSchema, { from: timestampNow() }),
        }),
      ],
    });

    if (!response.accepted) {
      throw new Error(response.debug || "Server rejected update");
    }
  } catch (err) {
    replacedByFailedGeo.set(geoComponent, previousGeo);

    if (stillLive(entity.id, "geo", geoComponent)) {
      updateEntity(entity.id, { geo: lastUnfailedGeo(previousGeo) });
    }

    throw err;
  }
}

export function useEntityMutation() {
  const [isPending, setIsPending] = useState(false);

  const updateEntityLocation = async (
    entity: Entity,
    geo: { latitude: number; longitude: number; altitude?: number },
  ) => {
    setIsPending(true);

    try {
      await updateLocation(entity, geo);
    } catch (err) {
      throw err instanceof Error ? err : new Error(String(err));
    } finally {
      setIsPending(false);
    }
  };

  const updateRb = async (entity: Entity, points: readonly PathPoint[]) => {
    setIsPending(true);

    try {
      await updateDrawing(entity, "range", points);
    } catch (err) {
      throw err instanceof Error ? err : new Error(String(err));
    } finally {
      setIsPending(false);
    }
  };

  const pushDeviceConfig = async (
    entity: Entity,
    value: JsonObject,
  ): Promise<{ version: bigint }> => {
    assertLive(entity);

    const version = nextConfigVersion(entity);

    const configComponent = create(ConfigurationComponentSchema, {
      value,
      version,
    });

    setIsPending(true);

    try {
      const response = await worldClient.push({
        changes: [
          create(EntitySchema, {
            id: entity.id,
            config: configComponent,
            lifetime: create(LifetimeSchema, { from: timestampNow() }),
          }),
        ],
      });

      if (!response.accepted) {
        throw new Error(response.debug || "Server rejected config update");
      }

      return { version };
    } catch (err) {
      throw err instanceof Error ? err : new Error(String(err));
    } finally {
      setIsPending(false);
    }
  };

  const createDevice = async (parentId: string, deviceClass: string): Promise<string> => {
    assertShowingLive();

    const id = `${parentId}.${deviceClass}.${randomHex8()}`;

    setIsPending(true);

    try {
      const response = await worldClient.push({
        changes: [
          create(EntitySchema, {
            id,
            device: create(DeviceComponentSchema, { parent: parentId, class: deviceClass }),
          }),
        ],
      });

      if (!response.accepted) {
        throw new Error(response.debug || "Server rejected device creation");
      }

      return id;
    } catch (err) {
      throw err instanceof Error ? err : new Error(String(err));
    } finally {
      setIsPending(false);
    }
  };

  const removeDeviceConfig = async (entity: Entity) => {
    assertLive(entity);
    setIsPending(true);

    try {
      const replacement = clone(EntitySchema, entity);
      replacement.config = undefined;

      const response = await worldClient.push({
        replacements: [replacement],
      });

      if (!response.accepted) {
        throw new Error(response.debug || "Server rejected config removal");
      }
    } catch (err) {
      throw err instanceof Error ? err : new Error(String(err));
    } finally {
      setIsPending(false);
    }
  };

  const deleteDevice = async (entityId: string) => {
    assertShowingLive();
    setIsPending(true);

    try {
      await worldClient.expireEntity({ id: entityId });
    } catch (err) {
      throw err instanceof Error ? err : new Error(String(err));
    } finally {
      setIsPending(false);
    }
  };

  const clearDetections = async (): Promise<number> => {
    assertShowingLive();
    setIsPending(true);

    try {
      const response = await worldClient.expireEntity({
        filter: { component: [EntityComponent.EntityComponentDetection] },
      });

      return response.expired;
    } catch (err) {
      throw err instanceof Error ? err : new Error(String(err));
    } finally {
      setIsPending(false);
    }
  };

  return {
    updateEntityLocation,
    updateRb,
    pushDeviceConfig,
    removeDeviceConfig,
    createDevice,
    deleteDevice,
    clearDetections,
    isPending,
  };
}
