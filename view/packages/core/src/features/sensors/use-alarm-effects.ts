import type { Entity } from "@projectqai/proto/world";
import { useEffect } from "react";

import { getLiveEntities, getLiveEntity, useEntityStore } from "../aware/store/entity-store";
import { entityToSensorData, hasHardwareAlarm } from "./adapter";
import { useAlarmStore } from "./alarm-store";

const monitoredEntities = new Map<string, number>();
const everShownSensors = new Set<string>();
let onShown: ((entityId: string) => void) | null = null;

export function registerMonitoredEntity(entityId: string) {
  monitoredEntities.set(entityId, (monitoredEntities.get(entityId) ?? 0) + 1);
  everShownSensors.add(entityId);
  onShown?.(entityId);

  return () => {
    const count = monitoredEntities.get(entityId) ?? 0;
    if (count <= 1) monitoredEntities.delete(entityId);
    else monitoredEntities.set(entityId, count - 1);
  };
}

type Trigger = ReturnType<typeof useAlarmStore.getState>["trigger"];

// Only hardware alarms trigger the modal. Software thresholds only affect glow.
// Only monitors entities bound to a sensor widget.
export function watchAlarms(trigger: Trigger): () => void {
  const previousHwAlarm = new Map<string, boolean>();
  const risenWhileHidden = new Set<string>();

  const raise = (entity: Entity) => {
    const data = entityToSensorData(entity);

    if (!data?.reading) return;

    if (data.isLocked || data.isSilent) return;

    const levelCode =
      data.reading.shape === "levels" && data.reading.levels.length
        ? data.reading.levels.reduce((a, b) => (a.value > b.value ? a : b)).code
        : undefined;

    trigger(data.id, data.name, data.kind, data.reading, levelCode);
  };

  const follow = (entities: ReadonlyMap<string, Entity>) => {
    for (const entityId of everShownSensors) {
      const entity = entities.get(entityId);

      if (!entity) continue;

      const hwAlarm = hasHardwareAlarm(entity);
      const wasAlarming = previousHwAlarm.get(entityId) ?? false;
      previousHwAlarm.set(entityId, hwAlarm);

      if (!hwAlarm) risenWhileHidden.delete(entityId);

      if (!hwAlarm || wasAlarming) continue;

      if (monitoredEntities.has(entityId)) raise(entity);
      else risenWhileHidden.add(entityId);
    }
  };

  onShown = (entityId) => {
    follow(getLiveEntities());

    if (!risenWhileHidden.delete(entityId)) return;

    const entity = getLiveEntity(entityId);

    if (entity) raise(entity);
  };

  const unsub = useEntityStore.subscribe(() => follow(getLiveEntities()));

  return () => {
    unsub();
    onShown = null;
  };
}

export function useAlarmEffects() {
  const trigger = useAlarmStore((s) => s.trigger);

  useEffect(() => watchAlarms(trigger), [trigger]);
}
