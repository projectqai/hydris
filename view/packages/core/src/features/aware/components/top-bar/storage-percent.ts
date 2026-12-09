/**
 * How much of its budget the recording uses, as shown. Below 10% it has a decimal, so a recording
 * that is starting does not read 0%.
 */
export function storagePercent(bytes: number, budget: number): string {
  if (budget <= 0 || bytes <= 0) return "0";

  const p = Math.min(100, (bytes / budget) * 100);

  if (p >= 10) return String(Math.round(p));

  return p < 0.1 ? "<0.1" : p.toFixed(1);
}
