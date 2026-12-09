// deck.gl compares `data` by reference and recomputes and re-uploads every attribute of a layer whose
// data changed, so a layer is handed the same array for as long as its rows draw the same
export const NO_ROWS: never[] = [];

export function stableRows<T>(rows: T[]): T[] {
  return rows.length > 0 ? rows : NO_ROWS;
}

function sameRow<T extends object>(a: T, b: T): boolean {
  if (a === b) return true;

  if (Object.keys(a).length !== Object.keys(b).length) return false;

  for (const key in a) {
    const x = a[key];
    const y = b[key];

    if (x === y) continue;

    if (!Array.isArray(x) || !Array.isArray(y) || x.length !== y.length) return false;

    for (let i = 0; i < x.length; i++) {
      if (x[i] !== y[i]) return false;
    }
  }

  return true;
}

export type RowCache = <T extends object>(layerId: string, rows: T[]) => T[];

export function createRowCache(): RowCache {
  const kept = new Map<string, object[]>();

  return <T extends object>(layerId: string, rows: T[]): T[] => {
    // SAFETY: each caller passes one layer id with one row type, so the rows kept under it are T
    const previous = kept.get(layerId) as T[] | undefined;

    if (
      previous &&
      previous.length === rows.length &&
      rows.every((row, i) => sameRow(row, previous[i]!))
    ) {
      return previous;
    }

    const next = stableRows(rows);
    kept.set(layerId, next);

    return next;
  };
}
