import { type RefObject, useMemo, useState } from "react";
import type { MapRef } from "react-map-gl/maplibre";

import { MgrsGridLayer } from "../../layers/mgrs-grid-layer";
import type { BaseLayer } from "../../types";
import { buildMgrsGrid, updateMgrsGridBounds, type ViewportBounds } from "../../utils/mgrs-grid";

export function useMgrsGrid({
  mapRef,
  visible,
  zoom,
  baseLayer,
}: {
  mapRef: RefObject<MapRef | null>;
  visible: boolean;
  zoom: number;
  baseLayer: BaseLayer;
}) {
  const [viewportBounds, setViewportBounds] = useState<ViewportBounds | null>(null);
  const integerZoom = Math.floor(zoom);

  const gridBounds = useMemo(
    () => (viewportBounds ? updateMgrsGridBounds(viewportBounds) : null),
    [viewportBounds],
  );

  const gridGeometry = useMemo(
    () =>
      visible && gridBounds && viewportBounds
        ? buildMgrsGrid(gridBounds, integerZoom, viewportBounds)
        : null,
    [visible, gridBounds, viewportBounds, integerZoom],
  );

  const gridLayers = useMemo(
    () =>
      gridGeometry && viewportBounds
        ? [
            new MgrsGridLayer({
              id: "mgrs-grid",
              geometry: gridGeometry,
              bounds: viewportBounds,
              baseLayer,
            }),
          ]
        : [],
    [gridGeometry, viewportBounds, baseLayer],
  );

  const refreshViewportBounds = (ignoreCachedGrid = false) => {
    const bounds = mapRef.current?.getMap().getBounds();

    if (!bounds) return;

    const next = {
      west: bounds.getWest(),
      south: bounds.getSouth(),
      east: bounds.getEast(),
      north: bounds.getNorth(),
    };

    if (!ignoreCachedGrid && updateMgrsGridBounds(next, gridBounds) === gridBounds) return;

    setViewportBounds((previous) =>
      previous?.west === next.west &&
      previous.south === next.south &&
      previous.east === next.east &&
      previous.north === next.north
        ? previous
        : next,
    );
  };

  return { viewportBounds, gridGeometry, gridLayers, refreshViewportBounds };
}
