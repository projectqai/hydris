import type { ImageSource, Map as MaplibreMap } from "maplibre-gl";

import type { Promoted } from "../../engine/entity-table";
import type { EntityData } from "../../types";

type PluginMapLayerUi = {
  hiddenIds: ReadonlySet<string> | undefined;
  opacity: Readonly<Record<string, number>> | undefined;
};

export function touchesMapLayers(promoted: Promoted): boolean {
  if (promoted.fullRebuild) return true;

  for (const { before, after } of promoted.upserted.values()) {
    if (before?.mapLayer || after.mapLayer) return true;
  }

  for (const removed of promoted.removed.values()) {
    if (removed.mapLayer) return true;
  }

  return false;
}

// Raster tiles and images that entities carry as map layers, kept in step with the drawn entities. A new map
// style drops every source, so the style's load mounts them again. apiBase is the engine's origin.
export function createPluginMapLayers(map: MaplibreMap, apiBase: string) {
  // by map layer id, the url its source was mounted from
  const mounted = new Map<string, string>();
  let entities: () => Iterable<EntityData> = () => [];
  let ui: PluginMapLayerUi = { hiddenIds: undefined, opacity: undefined };

  const unmount = (id: string) => {
    const sourceId = `plugin-map-layer-${id}`;

    // vector tilesets add layers named after their source, so they match by prefix
    for (const layer of map.getStyle().layers ?? []) {
      if (layer.id === sourceId || layer.id.startsWith(sourceId + "-")) map.removeLayer(layer.id);
    }

    if (map.getSource(sourceId)) map.removeSource(sourceId);

    mounted.delete(id);
  };

  const sync = () => {
    if (!map.isStyleLoaded()) return;

    const wanted = new Set<string>();

    const mapLayers = [...entities()]
      .flatMap((e) => (e.mapLayer ? [{ id: e.id, layer: e.mapLayer }] : []))
      .sort((a, b) => {
        const za = a.layer.zIndex ?? 0;
        const zb = b.layer.zIndex ?? 0;

        return za === zb ? a.id.localeCompare(b.id) : za - zb;
      });

    for (const { id, layer } of mapLayers) {
      if (ui.hiddenIds?.has(id)) continue;

      // Offline basemaps render through the map style.
      if (layer.url?.startsWith("/tiles/")) continue;

      wanted.add(id);

      const sourceId = `plugin-map-layer-${id}`;
      const last = mounted.get(id);
      const opacity = ui.opacity?.[id] ?? (layer.opacity || 1);

      if (last && last !== layer.url) unmount(id);

      if (!map.getSource(sourceId)) {
        if (layer.kind === "tiles") {
          map.addSource(sourceId, {
            type: "raster",
            tiles: [`${apiBase}/map/${id}/{z}/{x}/{y}.png`],
            tileSize: 256,
          });
        } else {
          map.addSource(sourceId, {
            type: "image",
            url: `${apiBase}/map/${id}/image`,
            coordinates: [
              [layer.west!, layer.north!],
              [layer.east!, layer.north!],
              [layer.east!, layer.south!],
              [layer.west!, layer.south!],
            ],
          });
        }

        map.addLayer({ id: sourceId, type: "raster", source: sourceId });
      } else if (layer.kind === "image") {
        // SAFETY: an image layer's source is added as an image source above, and a new URL rebuilds it.
        (map.getSource(sourceId) as ImageSource).setCoordinates([
          [layer.west!, layer.north!],
          [layer.east!, layer.north!],
          [layer.east!, layer.south!],
          [layer.west!, layer.south!],
        ]);
      }

      map.setPaintProperty(sourceId, "raster-opacity", opacity);
      mounted.set(id, layer.url);
    }

    for (const id of mounted.keys()) {
      if (!wanted.has(id)) unmount(id);
    }
  };

  const onStyleLoad = () => {
    mounted.clear();
    sync();
  };

  map.on("style.load", onStyleLoad);

  return {
    update: (nextEntities: () => Iterable<EntityData>, nextUi: PluginMapLayerUi) => {
      entities = nextEntities;
      ui = nextUi;
      sync();
    },
    dispose: () => map.off("style.load", onStyleLoad),
  };
}
