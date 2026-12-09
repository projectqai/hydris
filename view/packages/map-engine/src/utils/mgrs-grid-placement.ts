type Position = [number, number];

export const LABEL_ROUNDOFF_PX = 1e-7;

export function clipLabelPolygon(
  polygon: Position[],
  boundary: Position[],
  padding: Position = [0, 0],
): Position[] {
  const orientation = Math.sign(
    boundary.reduce((area, a, i) => {
      const b = boundary[(i + 1) % boundary.length]!;

      return area + a[0] * b[1] - b[0] * a[1];
    }, 0),
  );

  for (const [i, a] of boundary.entries()) {
    const b = boundary[(i + 1) % boundary.length]!;
    const nx = orientation * (a[1] - b[1]);
    const ny = orientation * (b[0] - a[0]);
    const inset = Math.abs(nx) * padding[0] + Math.abs(ny) * padding[1];
    const input = polygon;
    polygon = [];

    for (const [j, start] of input.entries()) {
      const end = input[(j + 1) % input.length]!;
      const first = nx * (start[0] - a[0]) + ny * (start[1] - a[1]) - inset;
      const last = nx * (end[0] - a[0]) + ny * (end[1] - a[1]) - inset;
      const startsInside = first >= 0;
      const endsInside = last >= 0;

      if (startsInside) polygon.push(start);

      if (startsInside === endsInside) continue;
      const t = first / (first - last);
      polygon.push([start[0] + t * (end[0] - start[0]), start[1] + t * (end[1] - start[1])]);
    }
  }

  return polygon;
}

export function polygonCentroid(polygon: Position[]): Position | null {
  let area = 0;
  let x = 0;
  let y = 0;

  for (const [i, a] of polygon.entries()) {
    const b = polygon[(i + 1) % polygon.length]!;
    const cross = a[0] * b[1] - b[0] * a[1];
    area += cross;
    x += (a[0] + b[0]) * cross;
    y += (a[1] + b[1]) * cross;
  }

  if (area === 0) return null;

  return [x / (3 * area), y / (3 * area)];
}

// True when the point is inside every edge's half-plane, the polygon's kernel. A kernel point is
// inside the polygon even when the polygon is not convex, but not every inside point is in the kernel.
export function polygonKernelContains(polygon: Position[], point: Position): boolean {
  return clipLabelPolygon([point], polygon).length > 0;
}
