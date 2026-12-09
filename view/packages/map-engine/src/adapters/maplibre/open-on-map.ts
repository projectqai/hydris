export type OpenOnMap = {
  group: { rootId: string; minZoom: number | null } | null;
  stack: { offsets: Map<string, [number, number]>; minZoom: number } | null;
};

export type OpenOnMapEvent =
  | { type: "group-opened"; rootId: string; fittedZoom: number | null }
  | { type: "group-hidden"; rootId: string }
  | { type: "stack-spread"; offsets: Map<string, [number, number]>; zoom: number }
  | { type: "entity-clicked"; id: string; parentId: string | undefined }
  | { type: "cluster-clicked" }
  | { type: "map-cleared" }
  | { type: "zoomed"; zoom: number };

const ZOOM_TOLERANCE = 2;

export const NOTHING_OPEN: OpenOnMap = { group: null, stack: null };

export function nextOpenOnMap(open: OpenOnMap, event: OpenOnMapEvent): OpenOnMap {
  const { group, stack } = open;

  switch (event.type) {
    case "group-opened": {
      const minZoom =
        event.fittedZoom === null ? null : Math.floor(event.fittedZoom) - ZOOM_TOLERANCE;

      return { group: { rootId: event.rootId, minZoom }, stack };
    }

    case "group-hidden":
      return group?.rootId === event.rootId ? { group: null, stack } : open;

    case "stack-spread":
      return {
        group,
        stack: { offsets: event.offsets, minZoom: Math.floor(event.zoom) - ZOOM_TOLERANCE },
      };

    case "entity-clicked": {
      const inside = group?.rootId === event.id || group?.rootId === event.parentId;

      return group && !inside ? { group: null, stack } : open;
    }

    case "cluster-clicked":
      return group ? { group: null, stack } : open;

    case "map-cleared":
      return group || stack ? NOTHING_OPEN : open;

    case "zoomed": {
      const zoom = Math.floor(event.zoom);
      const groupBelow = group?.minZoom != null && zoom < group.minZoom;
      const stackBelow = stack !== null && zoom < stack.minZoom;

      if (!groupBelow && !stackBelow) return open;

      return { group: groupBelow ? null : group, stack: stackBelow ? null : stack };
    }
  }
}
