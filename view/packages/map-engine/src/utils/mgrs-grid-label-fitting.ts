import type { MapInset } from "../types";
import { GRID_ERROR_PX, type MgrsGridZone, type Position, squareReference } from "./mgrs-grid";
import type { GridLabelCandidate } from "./mgrs-grid-label-candidates";
import { mgrsLabelMetrics } from "./mgrs-grid-label-style";
import { clipLabelPolygon, polygonCentroid, polygonKernelContains } from "./mgrs-grid-placement";

export type GridLabelLayout = {
  project: (position: Position) => number[];
  unproject: (position: Position) => number[];
  width: number;
  height: number;
  insets: readonly MapInset[];
};

export type ScreenBounds = { left: number; right: number; top: number; bottom: number };

export type GridLabelViewport = Pick<
  GridLabelLayout,
  "project" | "unproject" | "width" | "height"
> & {
  zoneBounds: (zone: MgrsGridZone) => ScreenBounds;
};

export function fitSquareIdentifier(
  source: GridLabelCandidate,
  separator: string,
  layout: GridLabelViewport,
  groundOnly = false,
): GridLabelCandidate | null {
  const { area, zone, cell } = source;
  const label = { ...source.label, text: source.label.text.replace(" ", separator) };

  if (!area) return { ...source, label };

  const region = cell
    ? layout.zoneBounds(zone)
    : {
        left: Math.min(...area.map(([x]) => x)),
        right: Math.max(...area.map(([x]) => x)),
        top: Math.min(...area.map(([, y]) => y)),
        bottom: Math.max(...area.map(([, y]) => y)),
      };

  const metrics = mgrsLabelMetrics(label);
  const left = (groundOnly ? region.left : Math.max(0, region.left)) + metrics.halfWidth;

  const right =
    (groundOnly ? region.right : Math.min(layout.width, region.right)) - metrics.halfWidth;

  const top = (groundOnly ? region.top : Math.max(0, region.top)) + metrics.halfHeight;

  const bottom =
    (groundOnly ? region.bottom : Math.min(layout.height, region.bottom)) - metrics.halfHeight;

  if (left > right || top > bottom) return null;

  const centreOnlyMargin: Position = [GRID_ERROR_PX, GRID_ERROR_PX];
  const wholeBoxMargin: Position = [metrics.halfWidth, metrics.halfHeight];

  const centres = clipLabelPolygon(
    [
      [left, top],
      [right, top],
      [right, bottom],
      [left, bottom],
    ],
    area,
    cell ? centreOnlyMargin : wholeBoxMargin,
  );

  const center = centres.length < 3 ? null : polygonCentroid(centres);

  if (!center || !polygonKernelContains(centres, center)) return null;
  const ground = layout.unproject(center);
  label.position = [ground[0]!, ground[1]!];
  const anchor = layout.project(label.position);
  label.pixelOffset = [center[0] - anchor[0]!, center[1] - anchor[1]!];
  label.text = squareReference(zone, label.position, [0, 0]).replace(" ", separator);

  if (label.text.replace("\n", " ") !== source.label.text) return null;

  return { ...source, label };
}
