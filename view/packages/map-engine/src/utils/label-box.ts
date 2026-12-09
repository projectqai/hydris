export type LabelBox = { x: number; y: number; halfWidth: number; halfHeight: number };

export function clipLabelSegment(
  a: number[],
  b: number[],
  bounds: { left: number; right: number; top: number; bottom: number },
): [number, number] | null {
  let start = 0;
  let end = 1;

  for (const [origin, delta, min, max] of [
    [a[0]!, b[0]! - a[0]!, bounds.left, bounds.right],
    [a[1]!, b[1]! - a[1]!, bounds.top, bounds.bottom],
  ] as const) {
    if (delta === 0) {
      if (origin < min || origin > max) return null;
    } else {
      const first = (min - origin) / delta;
      const last = (max - origin) / delta;
      start = Math.max(start, Math.min(first, last));
      end = Math.min(end, Math.max(first, last));
    }
  }

  return start <= end ? [start, end] : null;
}

export function boxesOverlap(a: LabelBox, b: LabelBox): boolean {
  return (
    Math.abs(a.x - b.x) < a.halfWidth + b.halfWidth &&
    Math.abs(a.y - b.y) < a.halfHeight + b.halfHeight
  );
}
