import type { ActiveSensorSector, EntityData } from "../types";
import { decodeJson, type Json } from "./json";

export type MapViewState = {
  detectionsVisible: boolean;
  selectedId: string | null;
  trackedId: string | null;
};

// The map's input protocol. The engine owns it because it parses it, and core's delta builder produces it.
export type WireEntity = Omit<EntityData, "activeSectors"> & { activeSectors?: string[] };

export type WireDelta = {
  geoChanged: boolean;
  entities: WireEntity[];
  removed: string[];
  fullRebuild?: boolean;
  view?: MapViewState;
  moreChunks?: boolean;
};

export type MapDelta = {
  upserts: EntityData[];
  removed: readonly string[];
  // the store saw a position move or a removal
  geoChanged: boolean;
  fullRebuild: boolean;
  view: MapViewState | null;
  more: boolean;
};

function readWireEntity(entity: WireEntity): EntityData {
  return {
    ...entity,
    activeSectors: entity.activeSectors
      ? // SAFETY: the producer writes only sector names it read from ActiveSensorSector values
        new Set(entity.activeSectors as ActiveSensorSector[])
      : undefined,
  };
}

export function writeWireEntity(entity: EntityData): WireEntity {
  return {
    ...entity,
    activeSectors: entity.activeSectors ? Array.from(entity.activeSectors) : undefined,
  };
}

export function parseMapDelta(json: Json<WireDelta>): MapDelta {
  const wire = decodeJson(json);

  return {
    upserts: wire.entities.map(readWireEntity),
    removed: wire.removed,
    geoChanged: wire.geoChanged,
    fullRebuild: wire.fullRebuild ?? false,
    view: wire.view ?? null,
    more: wire.moreChunks ?? false,
  };
}
