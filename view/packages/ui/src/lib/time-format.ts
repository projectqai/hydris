import { format, isSameDay } from "date-fns";

const SECOND = 1000;
const DAY = 24 * 60 * 60 * SECOND;

/** The time of day, with the date when it falls on another day than now. */
export function fmtClock(t: number, now = Date.now()) {
  return format(new Date(t), isSameDay(t, now) ? "HH:mm:ss" : "yyyy-MM-dd HH:mm:ss");
}

export function fmtAgo(diffMs: number) {
  if (diffMs >= 2 * DAY) return `−${Math.floor(diffMs / DAY)}d`;

  const s = Math.max(0, Math.round(diffMs / 1000));
  const h = Math.floor(s / 3600);
  const m = Math.floor((s % 3600) / 60);
  const sec = s % 60;
  const mm = String(m).padStart(h ? 2 : 1, "0");
  const ss = String(sec).padStart(2, "0");

  return h ? `−${h}:${mm}:${ss}` : `−${mm}:${ss}`;
}

// The next moment fmtAgo(now - since) changes. It rounds, so that is half a second past each whole
// second since `since`; from two days on, each whole day.
export function nextAgoChange(since: number, now: number): number {
  const elapsed = now - since;

  if (elapsed >= 2 * DAY) return since + (Math.floor(elapsed / DAY) + 1) * DAY;

  const seconds = Math.floor((elapsed + SECOND / 2) / SECOND);
  const nextSecond = since + (seconds + 1) * SECOND - SECOND / 2;

  return Math.min(nextSecond, since + 2 * DAY);
}

/** A span, short: "40m", "2h30m", "3d". */
export function fmtSpan(span: number) {
  const m = Math.round(span / 60_000);

  if (m < 60) return `${m}m`;

  if (m < 24 * 60) return m % 60 ? `${Math.floor(m / 60)}h${m % 60}m` : `${m / 60}h`;

  return `${Math.round(m / (24 * 60))}d`;
}
