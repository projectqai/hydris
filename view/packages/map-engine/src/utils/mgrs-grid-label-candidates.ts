import { Bounds } from "@ngageoint/grid-js";
import { GridType, GridZones, MGRS, UTM } from "@ngageoint/mgrs-js";
import { MercatorCoordinate } from "maplibre-gl";

import { clipLabelSegment } from "./label-box";
import {
  gridCurveTolerance,
  type GridLine,
  type MetricLine,
  metricLineSquare,
  type MgrsGridGeometry,
  type MgrsGridZone,
  type Position,
  sampleGridCurve,
  snapToMetricLine,
  squareReference,
  type ViewportBounds,
} from "./mgrs-grid";
import { fitSquareIdentifier, type GridLabelViewport } from "./mgrs-grid-label-fitting";
import { LABEL_PADDING, type MgrsGridLabel, mgrsLabelMetrics } from "./mgrs-grid-label-style";
import { clipLabelPolygon } from "./mgrs-grid-placement";

export type GridLabelCandidate = {
  label: MgrsGridLabel;
  zone: MgrsGridZone;
  line?: MetricLine;
  area?: Position[];
  cell?: Position;
};

type GridCell = MgrsGridGeometry["cells"][number];

type Project = (position: Position) => number[];

type CellBounds = { left: number; right: number; top: number; bottom: number };

function createGenerationCache<Generation, Entry>(kept: number) {
  const generations = new Map<Generation, Map<string, Entry>>();

  return {
    at(generation: Generation): Map<string, Entry> {
      const existing = generations.get(generation);

      if (existing) return existing;

      const stale = [...generations.keys()].slice(0, Math.max(0, generations.size - kept + 1));

      for (const old of stale) generations.delete(old);

      const entries = new Map<string, Entry>();
      generations.set(generation, entries);

      return entries;
    },
    clear: () => generations.clear(),
  };
}

function boundaryCandidatesAt(
  zone: MgrsGridZone,
  position: Position,
  direction: Position,
): GridLabelCandidate[] {
  const reference = squareReference(zone, position, direction);

  return [" ", "\n"].map((separator) => {
    const label: MgrsGridLabel = {
      zone: zone.name,
      position,
      text: reference.replace(" ", separator),
      prefix: "",
      suffix: "",
      placement: "boundary",
      pixelOffset: [0, 0],
    };

    const metrics = mgrsLabelMetrics(label);
    label.pixelOffset = [
      direction[0] * (metrics.halfWidth + LABEL_PADDING[0]),
      direction[1] * (metrics.halfHeight + LABEL_PADDING[1]),
    ];

    return { label, zone };
  });
}

function zoneCandidates(zones: MgrsGridZone[], bounds: ViewportBounds): GridLabelCandidate[] {
  const candidates: GridLabelCandidate[] = [];

  for (const zone of zones) {
    if (
      zone.bounds[0] >= bounds.east ||
      zone.bounds[2] <= bounds.west ||
      zone.bounds[1] >= bounds.north ||
      zone.bounds[3] <= bounds.south
    )
      continue;

    const southwest = MercatorCoordinate.fromLngLat([
      Math.max(bounds.west, zone.bounds[0]),
      Math.max(bounds.south, zone.bounds[1]),
    ]);

    const northeast = MercatorCoordinate.fromLngLat([
      Math.min(bounds.east, zone.bounds[2]),
      Math.min(bounds.north, zone.bounds[3]),
    ]);

    const center = new MercatorCoordinate(
      (southwest.x + northeast.x) / 2,
      (southwest.y + northeast.y) / 2,
    ).toLngLat();

    candidates.push({
      zone,
      label: {
        zone: zone.name,
        position: [center.lng, center.lat],
        text: zone.name,
        prefix: "",
        suffix: "",
        pixelOffset: [0, 0],
        placement: "zone",
      },
    });
  }

  return candidates;
}

type CellLine = Pick<GridLine, "axis" | "value"> & { segments: [Position, Position][] };

const cellLines = new WeakMap<GridCell, CellLine[]>();

function groupCellLines(cell: GridCell): CellLine[] {
  const cached = cellLines.get(cell);

  if (cached) return cached;
  const groups = new Map<string, CellLine>();

  for (const { axis, value, path } of cell.lines) {
    const [start, end] = path;

    if (!start || !end) continue;
    const key = `${axis}:${value}`;
    let group = groups.get(key);

    if (!group) {
      group = { axis, value, segments: [] };
      groups.set(key, group);
    }

    group.segments.push([start, end]);
  }

  const grouped = [...groups.values()];
  cellLines.set(cell, grouped);

  return grouped;
}

function clipCellLines(cell: GridCell, bounds: CellBounds): MetricLine[] {
  const lines: MetricLine[] = [];

  for (const { axis, value, segments } of groupCellLines(cell)) {
    const paths: Position[][] = [];

    for (const [start, end] of segments) {
      const clipped = clipLabelSegment(start, end, bounds);

      if (!clipped) continue;
      paths.push(
        clipped.map(
          (fraction): Position => [
            start[0] + fraction * (end[0] - start[0]),
            start[1] + fraction * (end[1] - start[1]),
          ],
        ),
      );
    }

    if (paths.length)
      lines.push({ axis, value, zone: cell.zone, precision: cell.precision, paths });
  }

  return lines;
}

type SquareClip = { clip: Position[]; zoom: number };

function squareClip(bounds: CellBounds, project: Project): SquareClip {
  const southwest = project([bounds.left, bounds.top]);
  const northeast = project([bounds.right, bounds.bottom]);

  const clip: Position[] = [
    [southwest[0]!, northeast[1]!],
    [northeast[0]!, northeast[1]!],
    [northeast[0]!, southwest[1]!],
    [southwest[0]!, southwest[1]!],
  ];

  const worldWidth = ((northeast[0]! - southwest[0]!) * 360) / (bounds.right - bounds.left);

  return { clip, zoom: Math.log2(worldWidth / 512) };
}

function zoneSquares(zone: MgrsGridZone, bounds: CellBounds): Position[] {
  const step = GridType.HUNDRED_KILOMETER;

  const visible = Bounds.degrees(
    bounds.left - zone.longitudeOffset,
    bounds.top,
    bounds.right - zone.longitudeOffset,
    bounds.bottom,
  );

  const gridZone = GridZones.getGridZone(zone.number, zone.name.slice(-1));
  const range = gridZone.getDrawBounds(visible, step)!;
  const squares: Position[] = [];

  for (let easting = range.getMinLongitude(); easting < range.getMaxLongitude(); easting += step) {
    for (
      let northing = range.getMinLatitude();
      northing < range.getMaxLatitude();
      northing += step
    ) {
      squares.push([easting, northing]);
    }
  }

  return squares;
}

function squareAreaCandidate(
  zone: MgrsGridZone,
  [easting, northing]: Position,
  { clip, zoom }: SquareClip,
  project: Project,
  cell?: Position,
): GridLabelCandidate | null {
  const step = GridType.HUNDRED_KILOMETER;
  const polygon = squarePolygon(zone, easting, northing, zoom, project);
  const area = clipLabelPolygon(polygon, clip);

  if (area.length < 3) return null;
  const center = UTM.point(zone.number, zone.hemisphere, easting + step / 2, northing + step / 2);
  const square = MGRS.getColumnRowId(easting + step / 2, northing + step / 2, zone.number);

  return {
    zone,
    label: {
      zone: zone.name,
      position: [center.getLongitude() + zone.longitudeOffset, center.getLatitude()],
      text: `${zone.name} ${square}`,
      prefix: "",
      suffix: "",
      placement: "square",
      pixelOffset: [0, 0],
    },
    area,
    cell,
  };
}

function squareAreaCandidates(
  zone: MgrsGridZone,
  bounds: CellBounds,
  project: Project,
): GridLabelCandidate[] {
  const screen = squareClip(bounds, project);
  const candidates: GridLabelCandidate[] = [];

  for (const square of zoneSquares(zone, bounds)) {
    const candidate = squareAreaCandidate(zone, square, screen, project);

    if (candidate) candidates.push(candidate);
  }

  return candidates;
}

function distributedCells(squares: { cell: Position; fits: boolean }[]): Position[] {
  const feasible = squares.filter(({ fits }) => fits);

  if (!feasible.length) return [];
  const countingBound = 3;

  const selectAxis = (
    values: number[],
    extent: number[],
    spacing = countingBound,
    round = Math.round,
  ) => {
    const first = Math.min(...values);
    const last = Math.max(...values);
    const edgeReach = Math.max(first - Math.min(...extent), Math.max(...extent) - last);
    const gap = Math.max(1, spacing - edgeReach);
    const intervals = Math.ceil((last - first) / gap);

    return new Set(
      Array.from({ length: intervals + 1 }, (_, index) =>
        intervals === 0 ? first : first + round((index * (last - first)) / intervals),
      ),
    );
  };

  const selected = new Set<Position>();

  const rows = selectAxis(
    feasible.map(({ cell }) => cell[1]),
    squares.map(({ cell }) => cell[1]),
  );

  for (const [rowIndex, row] of [...rows].entries()) {
    const candidates = feasible.filter(({ cell }) => cell[1] === row);

    if (!candidates.length) continue;

    const columns = selectAxis(
      candidates.map(({ cell }) => cell[0]),
      squares.flatMap(({ cell }) => (cell[1] === row ? [cell[0]] : [])),
      countingBound + 1,
      rowIndex % 2 === 0 ? Math.floor : Math.round,
    );

    for (const { cell } of candidates) {
      if (columns.has(cell[0])) selected.add(cell);
    }
  }

  return squares.flatMap(({ cell }) => (selected.has(cell) ? [cell] : []));
}

// Keyed by projection scale. A pan only translates the squares on screen, so the chosen cells hold
// until the scale changes.
const squareDistributions = createGenerationCache<string, Position[]>(1);

export function resetSquareDistributions() {
  squareDistributions.clear();
}

function distributedSquareCandidates(
  zone: MgrsGridZone,
  viewport: GridLabelViewport,
  scale: string,
): GridLabelCandidate[] {
  const step = GridType.HUNDRED_KILOMETER;

  const bounds = {
    left: zone.bounds[0],
    right: zone.bounds[2],
    top: zone.bounds[1],
    bottom: zone.bounds[3],
  };

  const screen = squareClip(bounds, viewport.project);
  const distributions = squareDistributions.at(scale);
  const key = `${zone.name}:${zone.longitudeOffset}`;
  let cells = distributions.get(key);

  if (!cells) {
    const squares: { cell: Position; fits: boolean }[] = [];

    for (const [easting, northing] of zoneSquares(zone, bounds)) {
      const source = squareAreaCandidate(zone, [easting, northing], screen, viewport.project);

      if (!source) continue;
      squares.push({
        cell: [easting / step, northing / step],
        fits: [" ", "\n"].some((separator) =>
          fitSquareIdentifier(source, separator, viewport, true),
        ),
      });
    }

    cells = distributedCells(squares);
    distributions.set(key, cells);
  }

  const candidates: GridLabelCandidate[] = [];

  for (const cell of cells) {
    const candidate = squareAreaCandidate(
      zone,
      [cell[0] * step, cell[1] * step],
      screen,
      viewport.project,
      cell,
    );

    if (candidate) candidates.push(candidate);
  }

  return candidates;
}

// Keyed by sampling tolerance. Two generations, because one frame can interleave two tolerances.
const squareRings = createGenerationCache<number, Position[]>(2);

function squareRing(
  zone: MgrsGridZone,
  easting: number,
  northing: number,
  zoom: number,
): Position[] {
  const rings = squareRings.at(gridCurveTolerance(zoom));
  const { number, hemisphere, longitudeOffset } = zone;
  const key = `${number}${hemisphere}:${longitudeOffset}:${easting}:${northing}`;
  const cached = rings.get(key);

  if (cached) return cached;

  const step = GridType.HUNDRED_KILOMETER;

  const corners: Position[] = [
    [easting, northing],
    [easting + step, northing],
    [easting + step, northing + step],
    [easting, northing + step],
  ];

  const ring: Position[] = [];

  for (const [index, corner] of corners.entries()) {
    const end = corners[(index + 1) % corners.length]!;

    const paths = sampleGridCurve((fraction) => {
      const point = UTM.point(
        zone.number,
        zone.hemisphere,
        corner[0] + fraction * (end[0] - corner[0]),
        corner[1] + fraction * (end[1] - corner[1]),
      );

      return [point.getLongitude() + zone.longitudeOffset, point.getLatitude()];
    }, zoom);

    for (const [start] of paths) ring.push(start!);
  }

  rings.set(key, ring);

  return ring;
}

function squarePolygon(
  zone: MgrsGridZone,
  easting: number,
  northing: number,
  zoom: number,
  project: Project,
): Position[] {
  return squareRing(zone, easting, northing, zoom).map((position) => {
    const point = project(position);

    return [point[0]!, point[1]!];
  });
}

function lineCandidate(
  line: MetricLine,
  position: Position,
  placement: "left" | "bottom",
): GridLabelCandidate {
  const { zone, precision } = line;
  position = snapToMetricLine(line, position);
  const square = metricLineSquare(line, position);

  const text =
    precision === GridType.HUNDRED_KILOMETER
      ? square
      : Math.floor((line.value % GridType.HUNDRED_KILOMETER) / precision)
          .toString()
          .padStart(Math.log10(GridType.HUNDRED_KILOMETER / precision), "0");

  return {
    zone,
    line,
    label: {
      zone: zone.name,
      position,
      text,
      prefix: "",
      suffix: "",
      pixelOffset: [0, 0],
      placement,
      axis: line.axis,
      value: line.value,
      precision,
      full: false,
      reference: `${zone.name} ${square}`,
    },
  };
}

const BOTTOM_ATTRIBUTION_BAR_PX = 16;

function edgeCandidate(
  line: MetricLine,
  viewport: Pick<GridLabelViewport, "project" | "unproject" | "height">,
): GridLabelCandidate {
  const { project, unproject, height } = viewport;
  const easting = line.axis === "easting";
  const placement = easting ? "bottom" : "left";
  const points = line.paths.flatMap((path) => path.map((position) => project(position)));

  const [x, y] = points.reduce((best, point) => {
    if (easting) return point[1]! > best[1]! ? point : best;

    return point[0]! < best[0]! ? point : best;
  });

  const [edgeLng, edgeLat] = unproject([x!, y!]);

  const { halfWidth, halfHeight } = mgrsLabelMetrics(
    lineCandidate(line, [edgeLng!, edgeLat!], placement).label,
  );

  const bottom = Math.min(y!, height - BOTTOM_ATTRIBUTION_BAR_PX);

  const [lng, lat] = unproject(
    easting
      ? [x!, bottom - halfHeight - LABEL_PADDING[1]]
      : [x! + halfWidth + LABEL_PADDING[0], y!],
  );

  return lineCandidate(line, [lng!, lat!], placement);
}

function lineCandidates(
  lines: MetricLine[],
  viewport: Pick<GridLabelViewport, "project" | "unproject" | "height">,
): GridLabelCandidate[] {
  return [...lines]
    .sort((a, b) => a.axis.localeCompare(b.axis) || a.value - b.value)
    .map((line) => edgeCandidate(line, viewport));
}

const DEGREES_PER_HUNDRED_KILOMETER = GridType.HUNDRED_KILOMETER / 111_320;

// `axis` is the coordinate index `value` fixes: 0 for the west and east edges, 1 for the others.
type ZoneEdge = { axis: 0 | 1; value: number; start: number; end: number; direction: 1 | -1 };

function clippedZoneEdges(zone: MgrsGridZone, bounds: ViewportBounds): ZoneEdge[] {
  const [west, south, east, north] = zone.bounds;
  const latitudes = { start: Math.max(bounds.south, south), end: Math.min(bounds.north, north) };
  const longitudes = { start: Math.max(bounds.west, west), end: Math.min(bounds.east, east) };

  return [
    { axis: 0, value: west, ...latitudes, direction: 1 },
    { axis: 0, value: east, ...latitudes, direction: -1 },
    { axis: 1, value: south, ...longitudes, direction: -1 },
    { axis: 1, value: north, ...longitudes, direction: 1 },
  ];
}

function edgeNamesAt(zone: MgrsGridZone, edge: ZoneEdge, along: number): GridLabelCandidate[] {
  const { axis, value, direction } = edge;

  return boundaryCandidatesAt(
    zone,
    axis === 0 ? [value, along] : [along, value],
    axis === 0 ? [direction, 0] : [0, direction],
  );
}

const edgeStepNames = new WeakMap<MgrsGridZone, Map<number, GridLabelCandidate[]>[]>();

function steppedEdgeNames(
  zone: MgrsGridZone,
  edgeIndex: number,
  edge: ZoneEdge,
): GridLabelCandidate[] {
  const { axis, value, start, end } = edge;
  let edges = edgeStepNames.get(zone);

  if (!edges) {
    edges = [new Map(), new Map(), new Map(), new Map()];
    edgeStepNames.set(zone, edges);
  }

  const steps = edges[edgeIndex]!;

  const spacing =
    DEGREES_PER_HUNDRED_KILOMETER / (axis === 0 ? 1 : Math.cos((value * Math.PI) / 180));

  const candidates: GridLabelCandidate[] = [];

  for (let index = Math.ceil(start / spacing); index * spacing <= end; index += 1) {
    let names = steps.get(index);

    if (!names) {
      names = edgeNamesAt(zone, edge, index * spacing);
      steps.set(index, names);
    }

    candidates.push(...names);
  }

  return candidates;
}

function boundaryCandidates(
  zones: Iterable<MgrsGridZone>,
  bounds: ViewportBounds,
): GridLabelCandidate[] {
  const candidates: GridLabelCandidate[] = [];

  for (const zone of zones) {
    for (const [edgeIndex, edge] of clippedZoneEdges(zone, bounds).entries()) {
      const { axis, value, start, end } = edge;

      const crossesView =
        axis === 0
          ? value > bounds.west && value < bounds.east
          : value > bounds.south && value < bounds.north;

      if (start >= end || !crossesView) continue;

      const stepped = steppedEdgeNames(zone, edgeIndex, edge);

      // The midpoint moves with the view, so an edge too short for a step stays out of the cache.
      candidates.push(...(stepped.length ? stepped : edgeNamesAt(zone, edge, (start + end) / 2)));
    }
  }

  return candidates;
}

export function buildGridLabelCandidates(
  geometry: MgrsGridGeometry,
  bounds: ViewportBounds,
  viewport: GridLabelViewport,
) {
  const { project } = viewport;

  const visibleCells = geometry.cells.filter(
    ({ bounds: cell }) =>
      cell[0] < bounds.east &&
      cell[2] > bounds.west &&
      cell[1] < bounds.north &&
      cell[3] > bounds.south,
  );

  const zones = new Map(
    visibleCells.map((cell) => [`${cell.zone.name}:${cell.zone.longitudeOffset}`, cell.zone]),
  );

  const candidates = visibleCells.length ? [] : zoneCandidates(geometry.zones, bounds);
  const squareZones = new Set<MgrsGridZone>();

  const worldWidth =
    ((project([bounds.east, 0])[0]! - project([bounds.west, 0])[0]!) * 360) /
    (bounds.east - bounds.west);

  const zoom = Math.round(Math.log2(worldWidth / 512) * 1e9) / 1e9;
  const origin = project([0, 0]);
  const east = project([1, 0]);

  const scale = [east[0]! - origin[0]!, east[1]! - origin[1]!]
    .map((delta) => Math.round(delta * 1e6))
    .join(",");

  for (const cell of [...visibleCells].sort((a, b) => a.id.localeCompare(b.id))) {
    const { zone, precision } = cell;

    const clipBounds = {
      left: Math.max(bounds.west, cell.bounds[0]),
      right: Math.min(bounds.east, cell.bounds[2]),
      top: Math.max(bounds.south, cell.bounds[1]),
      bottom: Math.min(bounds.north, cell.bounds[3]),
    };

    if (!squareZones.has(zone)) {
      squareZones.add(zone);
      candidates.push(
        ...(zoom < 6 && precision === GridType.HUNDRED_KILOMETER
          ? distributedSquareCandidates(zone, viewport, scale)
          : squareAreaCandidates(zone, clipBounds, project)),
      );
    }

    candidates.push(...lineCandidates(clipCellLines(cell, clipBounds), viewport));
  }

  return {
    candidates: [...boundaryCandidates(zones.values(), bounds), ...candidates],
    zoneCount: zones.size,
  };
}
