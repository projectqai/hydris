import type { Bounds } from "@ngageoint/grid-js";
import { GridType, MGRS, UTM } from "@ngageoint/mgrs-js";

import type { LocationResult } from "../../../lib/location-search";
import { formatDistance } from "./format-kinematics";

type Point = { lat: number; lng: number };

export type GoToTarget = Point & { bounds?: Point[]; precision?: string };

export function getAddressTarget(result: LocationResult): GoToTarget {
  const bounds = result.boundingbox?.map(Number);

  return {
    lat: Number(result.lat),
    lng: Number(result.lon),
    bounds: bounds
      ? [
          { lat: bounds[0]!, lng: bounds[2]! },
          { lat: bounds[1]!, lng: bounds[3]! },
        ]
      : undefined,
  };
}

export function parseMgrsTarget(value: string): GoToTarget | null {
  const cleaned = value.replace(/\s+/g, "").toUpperCase();

  if (!cleaned) return null;

  try {
    // Read the precision from the typed text. A parsed instance infers it from trailing zeroes.
    const size = MGRS.precision(cleaned);
    // Explicit offsets avoid the digitless parser shifting a clipped corner into another cell.
    const mgrs = MGRS.parse(size === GridType.HUNDRED_KILOMETER ? `${cleaned}0000000000` : cleaned);

    if (size === GridType.GZD) {
      const bounds = mgrs.getGridZone().getBounds();

      return {
        lat: (bounds.getSouth() + bounds.getNorth()) / 2,
        lng: (bounds.getWest() + bounds.getEast()) / 2,
        bounds: [
          { lat: bounds.getSouth(), lng: bounds.getWest() },
          { lat: bounds.getNorth(), lng: bounds.getEast() },
        ],
        precision: "Grid zone",
      };
    }

    const target = getMgrsCellTarget(mgrs.toUTM(), size, mgrs.getGridZone().getBounds());

    if (!target) return null;

    return {
      ...target,
      precision:
        size === GridType.METER
          ? undefined
          : `${formatDistance(size, { precision: "integer", unitStyle: "spaced" })} square`,
    };
  } catch {
    return null;
  }
}

function getMgrsCellTarget(utm: UTM, size: number, zoneBounds: Bounds): GoToTarget | null {
  const easting = Math.floor(utm.getEasting() / size) * size;
  const northing = Math.floor(utm.getNorthing() / size) * size;

  const pointAt = (east: number, north: number): Point => {
    const point = UTM.point(utm.getZone(), utm.getHemisphere(), east, north);

    return { lat: point.getLatitude(), lng: point.getLongitude() };
  };

  const inZone = ({ lat, lng }: Point) =>
    lat >= zoneBounds.getSouth() &&
    lat <= zoneBounds.getNorth() &&
    lng >= zoneBounds.getWest() &&
    lng <= zoneBounds.getEast();

  const corners = [
    [easting, northing],
    [easting + size, northing],
    [easting + size, northing + size],
    [easting, northing + size],
  ].map(([east, north]) => ({ east: east!, north: north!, ...pointAt(east!, north!) }));

  const center = pointAt(easting + size / 2, northing + size / 2);

  if (!Number.isFinite(center.lat) || !Number.isFinite(center.lng)) return null;

  if (corners.every(inZone)) {
    return { ...center, bounds: corners.map(({ lat, lng }) => ({ lat, lng })) };
  }

  const crossing = (
    a: (typeof corners)[number],
    b: (typeof corners)[number],
    axis: keyof Point,
    value: number,
  ): Point | null => {
    if (
      a[axis] === b[axis] ||
      value < Math.min(a[axis], b[axis]) ||
      value > Math.max(a[axis], b[axis])
    ) {
      return null;
    }

    let low = 0;
    let high = 1;
    const increasing = a[axis] < b[axis];

    // Grid-aligned edges do not cross the central meridian or equator, so coordinates are monotone.
    // Follow the UTM edge rather than a straight chord between its degree-space endpoints.
    for (let i = 0; i < 32; i++) {
      const t = (low + high) / 2;
      const point = pointAt(a.east + t * (b.east - a.east), a.north + t * (b.north - a.north));
      const before = point[axis] < value;

      if (before === increasing) low = t;
      else high = t;
    }

    const t = (low + high) / 2;

    return {
      ...pointAt(a.east + t * (b.east - a.east), a.north + t * (b.north - a.north)),
      [axis]: value,
    };
  };

  const bounds = corners.flatMap((corner) =>
    inZone(corner) ? [{ lat: corner.lat, lng: corner.lng }] : [],
  );

  for (const [index, a] of corners.entries()) {
    const b = corners[(index + 1) % corners.length]!;

    for (const [axis, value] of [
      ["lat", zoneBounds.getSouth()],
      ["lat", zoneBounds.getNorth()],
      ["lng", zoneBounds.getWest()],
      ["lng", zoneBounds.getEast()],
    ] as const) {
      const point = crossing(a, b, axis, value);

      if (point && inZone(point)) bounds.push(point);
    }
  }

  for (const corner of [
    zoneBounds.getSouthwest(),
    zoneBounds.getSoutheast(),
    zoneBounds.getNortheast(),
    zoneBounds.getNorthwest(),
  ]) {
    const projected = UTM.from(corner, utm.getZone(), utm.getHemisphere());

    if (
      projected.getEasting() >= easting &&
      projected.getEasting() <= easting + size &&
      projected.getNorthing() >= northing &&
      projected.getNorthing() <= northing + size
    ) {
      bounds.push({ lat: corner.getLatitude(), lng: corner.getLongitude() });
    }
  }

  if (bounds.length === 0) return null;

  const lat = (Math.min(...bounds.map((p) => p.lat)) + Math.max(...bounds.map((p) => p.lat))) / 2;

  const longitudes = corners.flatMap((a, index) => {
    const point = crossing(a, corners[(index + 1) % corners.length]!, "lat", lat);

    return point ? [point.lng] : [];
  });

  const west = Math.max(zoneBounds.getWest(), Math.min(...longitudes));
  const east = Math.min(zoneBounds.getEast(), Math.max(...longitudes));

  // mgrs-js rounds degrees to 1e-7, so a sliver of the cell along the zone edge can collapse to a line.
  if (west > east) return null;

  return { lat, lng: (west + east) / 2, bounds };
}

const MAX_MERCATOR_LATITUDE = Math.atan(Math.sinh(Math.PI));
const WORLD_SIZE_AT_ZOOM_0 = 512;

function mercatorY(latitude: number) {
  const radians = Math.max(
    -MAX_MERCATOR_LATITUDE,
    Math.min(MAX_MERCATOR_LATITUDE, (latitude * Math.PI) / 180),
  );

  return Math.asinh(Math.tan(radians)) / (2 * Math.PI);
}

export function getGoToZoom(
  target: GoToTarget,
  currentZoom: number,
  viewport: { width: number; height: number } | null,
): number | undefined {
  if (!target.bounds || !viewport || viewport.width <= 0 || viewport.height <= 0) return;

  const centerY = mercatorY(target.lat);
  let halfWidth = 0;
  let halfHeight = 0;

  for (const corner of target.bounds) {
    const longitudeDelta = ((corner.lng - target.lng + 540) % 360) - 180;
    halfWidth = Math.max(halfWidth, Math.abs(longitudeDelta) / 360);
    halfHeight = Math.max(halfHeight, Math.abs(mercatorY(corner.lat) - centerY));
  }

  const fitWorldSize = Math.min(
    viewport.width / (2 * halfWidth),
    viewport.height / (2 * halfHeight),
  );

  const fitZoom = Math.log2(fitWorldSize / WORLD_SIZE_AT_ZOOM_0);

  return fitZoom < currentZoom ? fitZoom : undefined;
}
