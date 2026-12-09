import type { Entity } from "@projectqai/proto/world";

import { getLiveEntity } from "../store/entity-store";

export function isOfflineMap(e: Entity): boolean {
  return e.mapLayer?.source.case === "tiles" && e.mapLayer.source.value.url.startsWith("/tiles/");
}

// The basemap belongs to the node, not to the instant shown. The map draws it from its tile url,
// since a recorded instant may lack the entity.
export function mapBaseLayer(offlineBasemapId: string | null, layer: string): string {
  const basemap = offlineBasemapId ? getLiveEntity(offlineBasemapId) : undefined;

  return basemap?.mapLayer?.source.case === "tiles" && isOfflineMap(basemap)
    ? basemap.mapLayer.source.value.url
    : layer;
}
