export const WINDOWS = [
  { id: "1m", ms: 60_000 },
  { id: "5m", ms: 5 * 60_000 },
  { id: "15m", ms: 15 * 60_000 },
  { id: "1h", ms: 60 * 60_000 },
  { id: "6h", ms: 6 * 60 * 60_000 },
  { id: "24h", ms: 24 * 60 * 60_000 },
  // everything recorded, however long ago (imports may be years old)
  { id: "all", ms: 0 },
] as const;

export type WindowId = (typeof WINDOWS)[number]["id"];

export const SPEEDS = [1, 10, 60] as const;

export type Speed = (typeof SPEEDS)[number];
