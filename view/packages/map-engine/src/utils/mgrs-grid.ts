import { Bounds, type Hemisphere, Point } from "@ngageoint/grid-js";
import {
  type GridLine as MgrsGridLine,
  Grids,
  GridType,
  type GridZone,
  GridZones,
  MGRS,
  MGRSConstants,
  UTM,
} from "@ngageoint/mgrs-js";
import { MercatorCoordinate } from "maplibre-gl";

export type ViewportBounds = { west: number; south: number; east: number; north: number };

export type Position = [number, number];

type GridPath = Position[];

export type MgrsGridZone = {
  name: string;
  number: number;
  hemisphere: Hemisphere;
  longitudeOffset: number;
  bounds: [number, number, number, number];
};

export type GridLine = {
  axis: "easting" | "northing";
  value: number;
  path: GridPath;
};

export type MetricLine = Pick<GridLine, "axis" | "value"> & {
  zone: MgrsGridZone;
  precision: number;
  paths: GridPath[];
};

export type MgrsGridGeometry = {
  zones: MgrsGridZone[];
  zoneLines: GridPath[];
  cells: {
    id: string;
    zone: MgrsGridZone;
    precision: number;
    bounds: [number, number, number, number];
    lines: GridLine[];
  }[];
};

type LongitudeSpan = Pick<ViewportBounds, "west" | "east">;

const grids = Grids.create();
const ZONE_GRID = grids.getGrid(GridType.GZD)!;
const HUNDRED_KILOMETER_GRID = grids.getGrid(GridType.HUNDRED_KILOMETER)!;

// Finest first. A grid type's value is its square size in metres.
const METRIC_GRID_TYPES = [GridType.HUNDRED_METER, GridType.KILOMETER, GridType.TEN_KILOMETER];
const MAX_SQUARES_ACROSS = 5.25;
const TILE_SIZE_PX = 512;
export const GRID_ERROR_PX = 0.25;
const GRID_MAX_DEPTH = 8;
const INWARD_STEP_METERS = 0.5;

// Where zone widths change between bands, as at the Norway and Svalbard exceptions, adjacent zones
// report a shared boundary as overlapping spans with different endpoints. Merging collinear runs
// draws the translucent stroke once. Deduplicating by endpoints would still draw the overlap twice.
function mergeZoneLines(paths: GridPath[]): GridPath[] {
  const runs = new Map<string, { axis: 0 | 1; constant: number; spans: [number, number][] }>();
  const merged: GridPath[] = [];

  for (const path of paths) {
    const [a, b] = path;

    if (path.length !== 2 || !a || !b || (a[0] !== b[0] && a[1] !== b[1])) {
      merged.push(path);
      continue;
    }

    const axis = a[0] === b[0] ? 0 : 1;
    const constant = a[axis];
    const along = axis === 0 ? 1 : 0;
    const key = `${axis}:${constant}`;
    const run = runs.get(key) ?? { axis, constant, spans: [] };
    run.spans.push([Math.min(a[along], b[along]), Math.max(a[along], b[along])]);
    runs.set(key, run);
  }

  for (const { axis, constant, spans } of runs.values()) {
    spans.sort((first, second) => first[0] - second[0]);
    let [low, high] = spans[0]!;

    const emit = () =>
      merged.push(
        axis === 0
          ? [
              [constant, low],
              [constant, high],
            ]
          : [
              [low, constant],
              [high, constant],
            ],
      );

    for (const [start, end] of spans.slice(1)) {
      if (start > high) {
        emit();
        [low, high] = [start, end];
        continue;
      }

      high = Math.max(high, end);
    }

    emit();
  }

  return merged;
}

function zoneUtm(zone: MgrsGridZone, position: Position) {
  return UTM.from(
    Point.degrees(position[0] - zone.longitudeOffset, position[1]),
    zone.number,
    zone.hemisphere,
  );
}

export function worldCopyOffset(from: LongitudeSpan, to: LongitudeSpan): number {
  return 360 * Math.round((to.west + to.east - from.west - from.east) / 720);
}

export function snapToMetricLine(line: MetricLine, position: Position): Position {
  const { zone, axis, value } = line;
  // mgrs-js reads Hemisphere.NORTH (0) as missing and takes the hemisphere from the point, so a
  // position just south of a northern zone's equator edge would gain the 10,000 km southern offset.
  const latitude = Math.min(Math.max(position[1], zone.bounds[1]), zone.bounds[3]);
  const coordinate = zoneUtm(zone, [position[0], latitude]);

  const point = UTM.point(
    zone.number,
    zone.hemisphere,
    axis === "easting" ? value : coordinate.getEasting(),
    axis === "northing" ? value : coordinate.getNorthing(),
  );

  return [point.getLongitude() + zone.longitudeOffset, point.getLatitude()];
}

export function metricLineSquare(line: MetricLine, position: Position): string {
  const { zone, axis, value } = line;
  const coordinate = zoneUtm(zone, position);

  return MGRS.getColumnRowId(
    axis === "easting" ? value : coordinate.getEasting(),
    axis === "northing" ? value : coordinate.getNorthing(),
    zone.number,
  );
}

export function squareReference(zone: MgrsGridZone, position: Position, screenDirection: Position) {
  const utm = zoneUtm(zone, position);

  // Screen y grows southward, so a downward step lowers the northing.
  const square = MGRS.getColumnRowId(
    utm.getEasting() + screenDirection[0] * INWARD_STEP_METERS,
    utm.getNorthing() - screenDirection[1] * INWARD_STEP_METERS,
    zone.number,
  );

  return `${zone.name} ${square}`;
}

export function gridCurveTolerance(zoom: number): number {
  return GRID_ERROR_PX / (TILE_SIZE_PX * 2 ** Math.ceil(zoom));
}

export function sampleGridCurve(
  positionAt: (fraction: number) => [number, number],
  zoom: number,
): GridPath[] {
  const tolerance = gridCurveTolerance(zoom);
  const evaluated = new Map<number, { position: [number, number]; x: number; y: number }>();

  const sampleAt = (fraction: number) => {
    const cached = evaluated.get(fraction);

    if (cached) {
      return cached;
    }

    const position = positionAt(fraction);

    if (!position.every(Number.isFinite)) {
      return null;
    }

    const { x, y } = MercatorCoordinate.fromLngLat(position);

    if (!Number.isFinite(x) || !Number.isFinite(y)) {
      return null;
    }

    const sample = { position, x, y };
    evaluated.set(fraction, sample);

    return sample;
  };

  const paths: GridPath[] = [];

  const subdivide = (start: number, end: number, depth: number): boolean => {
    const startPoint = sampleAt(start);
    const endPoint = sampleAt(end);

    if (!startPoint || !endPoint) {
      return false;
    }

    const dx = endPoint.x - startPoint.x;
    const dy = endPoint.y - startPoint.y;
    const lengthSquared = dx * dx + dy * dy;

    const errors = [0.25, 0.5, 0.75].map((fraction) => {
      const point = sampleAt(start + (end - start) * fraction);

      if (!point) {
        return NaN;
      }

      let segmentFraction = 0;

      if (lengthSquared !== 0) {
        const projectedFraction =
          ((point.x - startPoint.x) * dx + (point.y - startPoint.y) * dy) / lengthSquared;

        segmentFraction = Math.max(0, Math.min(1, projectedFraction));
      }

      return Math.hypot(
        point.x - startPoint.x - segmentFraction * dx,
        point.y - startPoint.y - segmentFraction * dy,
      );
    });

    const error = Math.max(...errors);

    if (!Number.isFinite(error)) {
      return false;
    }

    if (error <= tolerance) {
      paths.push([startPoint.position, endPoint.position]);

      return true;
    }

    if (depth >= GRID_MAX_DEPTH) return false;

    const middle = (start + end) / 2;

    if (!subdivide(start, middle, depth + 1)) {
      return false;
    }

    return subdivide(middle, end, depth + 1);
  };

  if (!subdivide(0, 1, 0)) {
    return [];
  }

  return paths;
}

export function updateMgrsGridBounds(
  viewport: ViewportBounds,
  cached: ViewportBounds | null = null,
): ViewportBounds {
  if (cached) {
    const offset = worldCopyOffset(viewport, cached);

    if (
      viewport.west + offset >= cached.west &&
      viewport.east + offset <= cached.east &&
      viewport.south >= cached.south &&
      viewport.north <= cached.north
    )
      return cached;
  }

  const longitudePadding = (viewport.east - viewport.west) / 4;
  const latitudePadding = (viewport.north - viewport.south) / 4;

  return {
    west: viewport.west - longitudePadding,
    south: viewport.south - latitudePadding,
    east: viewport.east + longitudePadding,
    north: viewport.north + latitudePadding,
  };
}

export function buildMgrsGrid(
  bounds: ViewportBounds,
  zoom: number,
  viewport: ViewportBounds = bounds,
): MgrsGridGeometry {
  try {
    return generateMgrsGrid(bounds, zoom, viewport);
  } catch (error) {
    console.error("[MgrsGrid] Failed to build grid:", { bounds, zoom, viewport }, error);

    return { zones: [], zoneLines: [], cells: [] };
  }
}

function worldCopies(bounds: ViewportBounds) {
  const first = Math.floor((bounds.west + 180) / 360);
  const last = Math.ceil((bounds.east + 180) / 360) - 1;

  return Array.from({ length: last - first + 1 }, (_, index) => {
    const world = first + index;
    const offset = world * 360;

    return {
      world,
      offset,
      drawBounds: Bounds.degrees(
        Math.max(bounds.west - offset, MGRSConstants.MIN_LON),
        bounds.south,
        Math.min(bounds.east - offset, MGRSConstants.MAX_LON),
        bounds.north,
      ),
    };
  });
}

function shortSideMeters(viewport: ViewportBounds): number {
  const southwest = MercatorCoordinate.fromLngLat([viewport.west, viewport.south]);
  const northeast = MercatorCoordinate.fromLngLat([viewport.east, viewport.north]);

  const center = new MercatorCoordinate(
    (southwest.x + northeast.x) / 2,
    (southwest.y + northeast.y) / 2,
  );

  const shortSide = Math.min(northeast.x - southwest.x, southwest.y - northeast.y);

  return shortSide / center.meterInMercatorCoordinateUnits();
}

function zoneCanFillViewport(
  [west, south, east, north]: MgrsGridZone["bounds"],
  bounds: ViewportBounds,
  viewport: ViewportBounds,
): boolean {
  const viewportWidth = viewport.east - viewport.west;
  const viewportHeight = viewport.north - viewport.south;

  return (
    viewportWidth < east - west &&
    viewportHeight < north - south &&
    Math.min(bounds.east, east) - Math.max(bounds.west, west) >= viewportWidth &&
    Math.min(bounds.north, north) - Math.max(bounds.south, south) >= viewportHeight
  );
}

function sampleMetricLine(
  zone: MgrsGridZone,
  start: Point,
  end: Point,
  precision: number,
  zoom: number,
): GridLine[] {
  const a = UTM.from(start, zone.number, zone.hemisphere);
  const b = UTM.from(end, zone.number, zone.hemisphere);

  const vertical =
    Math.round(a.getNorthing() / precision) !== Math.round(b.getNorthing() / precision);

  // Longitude clipping can move the source's southwest endpoint off a vertical line.
  // Its northwest endpoint still supplies the original easting.
  const easting = Math.round(b.getEasting() / precision) * precision;
  const northing = Math.round(b.getNorthing() / precision) * precision;
  const axis = vertical ? "easting" : "northing";
  const value = vertical ? easting : northing;

  const paths = sampleGridCurve((fraction) => {
    const point = UTM.point(
      zone.number,
      zone.hemisphere,
      vertical ? easting : a.getEasting() + fraction * (b.getEasting() - a.getEasting()),
      vertical ? a.getNorthing() + fraction * (b.getNorthing() - a.getNorthing()) : northing,
    );

    return [point.getLongitude() + zone.longitudeOffset, point.getLatitude()];
  }, zoom);

  return paths.map((path) => ({ axis, value, path }));
}

function sampleMetricLines(
  lines: MgrsGridLine[] | undefined,
  zone: MgrsGridZone,
  precision: number,
  samplingZoom: number,
): GridLine[] | null {
  if (!lines?.length) return null;

  return lines.flatMap((line) =>
    sampleMetricLine(zone, line.getPoint1(), line.getPoint2(), precision, samplingZoom),
  );
}

// Whole zones rather than the view, so a pan reuses every zone already built at this zoom.
const hundredKilometerLineCache = new Map<string, GridLine[] | null>();
const HUNDRED_KILOMETER_CACHE_SIZE = 1024;

function hundredKilometerLines(
  zone: GridZone,
  labelZone: MgrsGridZone,
  samplingZoom: number,
): GridLine[] | null {
  const key = `${labelZone.name}:${labelZone.longitudeOffset}:${samplingZoom}`;
  const cached = hundredKilometerLineCache.get(key);

  if (cached !== undefined) return cached;

  const lines = sampleMetricLines(
    HUNDRED_KILOMETER_GRID.getLinesFromBounds(zone.getBounds(), zone),
    labelZone,
    GridType.HUNDRED_KILOMETER,
    samplingZoom,
  );

  if (hundredKilometerLineCache.size >= HUNDRED_KILOMETER_CACHE_SIZE) {
    hundredKilometerLineCache.delete(hundredKilometerLineCache.keys().next().value!);
  }

  hundredKilometerLineCache.set(key, lines);

  return lines;
}

function generateMgrsGrid(
  bounds: ViewportBounds,
  zoom: number,
  viewport: ViewportBounds,
): MgrsGridGeometry {
  const result: MgrsGridGeometry = { zones: [], zoneLines: [], cells: [] };
  const integerZoom = Math.floor(zoom);

  if (bounds.west >= bounds.east) {
    return result;
  }

  const shortSide = shortSideMeters(viewport);
  const metricType = METRIC_GRID_TYPES.find((type) => shortSide < MAX_SQUARES_ACROSS * type);

  const squareGrid = metricType
    ? grids.getGrid(metricType)!
    : HUNDRED_KILOMETER_GRID.isWithin(integerZoom)
      ? HUNDRED_KILOMETER_GRID
      : undefined;

  const activeGrids = squareGrid ? [ZONE_GRID, squareGrid] : [ZONE_GRID];
  const labelZones = ZONE_GRID.isLabelerWithin(integerZoom);
  const finerGrid = squareGrid ? undefined : HUNDRED_KILOMETER_GRID;
  // The geometry stays on screen until the next integer zoom, so curves meet that zoom's tolerance.
  const samplingZoom = integerZoom + 1;

  for (const { world, offset, drawBounds } of worldCopies(bounds)) {
    for (const zone of GridZones.getGridRange(drawBounds)) {
      if (!zone.isWithin(drawBounds)) continue;

      const zoneBounds = zone.getBounds();

      const labelZone: MgrsGridZone = {
        name: zone.getName(),
        number: zone.getNumber(),
        hemisphere: zone.getHemisphere(),
        longitudeOffset: offset,
        bounds: [
          zoneBounds.getWest() + offset,
          zoneBounds.getSouth(),
          zoneBounds.getEast() + offset,
          zoneBounds.getNorth(),
        ],
      };

      if (labelZones) {
        result.zones.push(labelZone);
      }

      // With zone lines only, a viewport inside one zone would show no lines at all.
      const zoneGrids =
        finerGrid && zoneCanFillViewport(labelZone.bounds, bounds, viewport)
          ? [...activeGrids, finerGrid]
          : activeGrids;

      for (const grid of zoneGrids) {
        if (grid.getType() === GridType.GZD) {
          for (const line of grid.getLinesFromBounds(drawBounds, zone) ?? []) {
            result.zoneLines.push(
              [line.getPoint1(), line.getPoint2()].map(
                (point): Position => [point.getLongitude() + offset, point.getLatitude()],
              ),
            );
          }

          continue;
        }

        const precision = grid.getPrecision();

        const cellLines =
          grid === HUNDRED_KILOMETER_GRID
            ? hundredKilometerLines(zone, labelZone, samplingZoom)
            : sampleMetricLines(
                grid.getLinesFromBounds(drawBounds, zone),
                labelZone,
                precision,
                samplingZoom,
              );

        if (!cellLines) continue;

        result.cells.push({
          id: `${zone.getName()}:${world}:${grid.getType()}`,
          zone: labelZone,
          precision,
          bounds: labelZone.bounds,
          lines: cellLines,
        });
      }
    }
  }

  result.zoneLines = mergeZoneLines(result.zoneLines);

  return result;
}
