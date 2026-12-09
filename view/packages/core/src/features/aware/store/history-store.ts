import { type Timestamp, timestampDate, timestampFromMs } from "@bufbuild/protobuf/wkt";
import { latestPerFrame } from "@hydris/ui/lib/latest-per-frame";
import { toast } from "@hydris/ui/lib/sonner";
import { panWindow, type TimeWindow, type TimeWindowLimits } from "@hydris/ui/lib/time-window";
import {
  type HistoryAffiliationCounts,
  type HistoryBucket,
  type HistoryEvent,
  type HistoryEventKind,
  type HistoryRangeResponse,
  HistoryTimeline,
} from "@projectqai/proto/history";
import type { Entity, EntityChangeEvent } from "@projectqai/proto/world";
import { ClassificationIdentity, EntityChange } from "@projectqai/proto/world";
import { create } from "zustand";

import { errorMessage } from "../../../lib/api/error-message";
import { identityStatus, type TrackStatus } from "../../../lib/api/use-track-utils";
import { historyClient, worldClient } from "../../../lib/api/world-client";
import { type HistoryAnchor, lineInstant, playheadAt } from "../utils/history-anchor";
import { diffHistory, type HistoryFrame } from "../utils/history-frame";
import {
  type LaneRow,
  laneRows,
  type LanesAnswered,
  type LanesCapped,
  lanesOutdated,
  newestAliveIn,
  rowsIn,
  type TaxonomyPick,
} from "../utils/history-lanes";
import { type Speed, type WindowId, WINDOWS } from "../utils/history-playback";
import { recorderStatus } from "../utils/recorder-status";
import { HISTORY_FILTER, LANE_FILTER } from "./entity-filters";
import { getLiveEntity, RECORDER_SERVICE, useEntityStore, useLiveEntity } from "./entity-store";
import { useSelectionStore } from "./selection-store";

export type HistoryMarker = {
  t: number;
  kind: HistoryEventKind;
  id: string;
  label: string;
  affiliation?: TrackStatus;
};

/** A bucket's changes, the ones among them accepted well after they happened, and the changes the
 * engine counted by their entity's affiliation, grouped as the map colours them. */
export type HistoryBar = {
  t: number;
  changes: number;
  late: number;
  affiliations: Partial<Record<TrackStatus, number>>;
};

/** A range chosen by zooming or panning: its span, and its right edge, null while it follows now. */
type ChosenRange = { span: number; end: number | null };

export type HistoryOverview = TimeWindow & {
  bucketMs: number;
  bars: HistoryBar[];
  markers: HistoryMarker[];
};

type ShownPart = "indicator" | "timeline" | "overview" | "rows";

type Drag = { held: false } | { held: true; refreshOnRelease: boolean };

const FREE: Drag = { held: false };

type HistoryState = {
  demand: Record<ShownPart, number>;
  hidden: boolean;
  /** the instant asked for and how playback runs from it; null when live */
  anchor: HistoryAnchor | null;
  /** the instant the newest seek asked for, until its answer is shown, it fails, or the app is
   * live. Answers to older seeks do not clear it. */
  asked: number | null;
  /** the sync switch: synced, everything placed where it happened, or unsynchronized, where this
   * node had it. Live cameras play in step or as they arrive. */
  timeline: HistoryTimeline;
  speed: Speed;
  windowId: WindowId;
  /** what zooming or panning chose; null shows the window preset */
  range: ChosenRange | null;
  overview: HistoryOverview | null;
  /** the timeline's left edge, and its right edge (now, or later than an older cursor) */
  start: number;
  end: number;
  /** the right edge is now and moves on with the clock */
  follows: boolean;
  min: number | null;
  bucketMs: number;
  bars: HistoryBar[];
  barsFor: (TimeWindow & { follows: boolean }) | null;
  markers: HistoryMarker[];
  /** the recorder answers; null until the first answer, false when history is disabled or
   * unreachable */
  available: boolean | null;
  error: string | null;
  /** the instant the last seek asked for and why it failed, while a recorded instant stays shown;
   * null once one is shown */
  seekError: { at: number; reason: string } | null;
  /** the engine left out entities of the instant shown; they come with their next change */
  snapshotCapped: boolean;
  drag: Drag;
  lanes: { rows: LaneRow[]; capped: LanesCapped | null } | null;
  lanesFor: LanesAnswered | null;
  openDetectors: readonly string[];
  /** why the last load of the lanes failed, while the lanes before it stay, or null once one loads */
  lanesError: string | null;
};

type HistoryActions = {
  refresh: () => Promise<void>;
  seek: (ms: number) => void;
  goLive: () => void;
  play: () => void;
  pause: () => void;
  togglePlay: () => void;
  setSpeed: (s: Speed) => void;
  setTimeline: (t: HistoryTimeline) => void;
  setWindow: (w: WindowId) => void;
  /** shows a range chosen by zooming or panning, kept within the recording up to now */
  setRange: (window: TimeWindow) => void;
  stepEvent: (dir: 1 | -1) => void;
  /** selects the entity of a pressed taxonomy row that the engine says appeared last there */
  selectNewestIn: (pick: TaxonomyPick) => void;
  /** a part is on screen, and the function it returns is for when it leaves */
  show: (part: ShownPart) => () => void;
  /** stops recording, or resumes it, through the recorder's taskables */
  toggleRecording: () => Promise<void>;
  toggleDetector: (id: string) => void;
  setDragging: (dragging: boolean) => void;
  /** the app is hidden (pause and hold, stop polling) or shown again */
  setHidden: (hidden: boolean) => void;
};

const POLL_MS = 5_000;
const MIN_POLL_MS = 1_000;
const WINDOW_GIVE_UP_MS = 15_000;

// the rows a timeline draws at most; the engine says when more matched
const MAX_LANES = 500;

const NEXT_LANES_SLACK_MS = 1_000;

// one snapshot that never answers would hold every later seek
const SNAPSHOT_TIMEOUT_MS = 15_000;

const PLAY_TICK_MS = 250;
export const PLAY_FROM_LIVE_INSET_MS = 1_000;
const MAX_STEP_MS = 1_000;

// the narrowest range a zoom stops at: the recorder's buckets are 10 s, so six bars
const MIN_RANGE_MS = 60_000;

// a range ending this close to now follows now
const LIVE_EDGE_MS = 10_000;

const windowMs = (id: WindowId) => WINDOWS.find((w) => w.id === id)?.ms ?? WINDOWS[0].ms;
const DEFAULT_WINDOW: WindowId = "5m";
const MIN_RECORDED_SPAN_MS = 15 * 60_000;
const ms = (t?: Timestamp) => (t ? timestampDate(t).getTime() : 0);

function recordedBounds(min: number | null, now: number): TimeWindow {
  return { from: Math.min(min ?? now, now - MIN_RECORDED_SPAN_MS), to: now };
}

export function rangeLimits(): TimeWindowLimits {
  return {
    minSpan: MIN_RANGE_MS,
    bounds: recordedBounds(useHistoryStore.getState().min, Date.now()),
  };
}

/**
 * The visible time range, and whether it ends now. A chosen range shows itself. Otherwise it is the
 * window ending now. When the cursor is older than that (imported or older history), the window
 * keeps the cursor a quarter from its right edge. "all" spans the recording from min to now.
 */
function windowRange(
  cursor: number | null,
  windowId: WindowId,
  min: number | null,
  range: ChosenRange | null,
  now = Date.now(),
): TimeWindow & { follows: boolean } {
  if (range) {
    const to = range.end ?? now;

    return { from: to - range.span, to, follows: range.end === null };
  }

  if (windowId === "all") return { ...recordedBounds(min, now), follows: true };

  const span = windowMs(windowId);
  const end = cursor !== null && cursor < now - span ? Math.min(now, cursor + span / 4) : now;

  return { from: end - span, to: end, follows: end === now };
}

function fitRange(window: TimeWindow, min: number | null, now: number): ChosenRange {
  const bounds = recordedBounds(min, now);

  const span = Math.min(
    bounds.to - bounds.from,
    Math.max(MIN_RANGE_MS, Math.round(window.to - window.from)),
  );

  const from = Math.round(window.from);
  const fitted = panWindow({ from, to: from + span }, 0, bounds);

  return { span, end: now - fitted.to < LIVE_EDGE_MS ? null : fitted.to };
}

export function fittedWindow(window: TimeWindow): TimeWindow {
  const now = Date.now();
  const range = fitRange(window, useHistoryStore.getState().min, now);
  const to = range.end ?? now;

  return { from: to - range.span, to };
}

/** A chosen range moved to show `at`, a quarter from its right edge, should `at` have left it. */
function rangeAround(range: ChosenRange, at: number, now = Date.now()): ChosenRange {
  const to = range.end ?? now;

  if (at >= to - range.span && at <= to) return range;

  const end = Math.min(now, at + range.span / 4);

  return { span: range.span, end: now - end < LIVE_EDGE_MS ? null : end };
}

const AFFILIATION_COUNTS = [
  ["friend", ClassificationIdentity.ClassificationIdentityFriend],
  ["hostile", ClassificationIdentity.ClassificationIdentityHostile],
  ["suspect", ClassificationIdentity.ClassificationIdentitySuspect],
  ["neutral", ClassificationIdentity.ClassificationIdentityNeutral],
  ["unknown", ClassificationIdentity.ClassificationIdentityUnknown],
  ["pending", ClassificationIdentity.ClassificationIdentityPending],
] as const;

function affiliations(counts: HistoryAffiliationCounts | undefined) {
  const grouped: HistoryBar["affiliations"] = {};

  for (const [field, identity] of AFFILIATION_COUNTS) {
    const n = counts?.[field] ?? 0;
    const status = identityStatus(identity);

    if (n > 0) grouped[status] = (grouped[status] ?? 0) + n;
  }

  return grouped;
}

const toBars = (buckets: HistoryBucket[]): HistoryBar[] =>
  buckets.map((b) => ({
    t: ms(b.from),
    changes: b.changes,
    late: b.late,
    affiliations: affiliations(b.affiliation),
  }));

const toMarkers = (events: HistoryEvent[]): HistoryMarker[] =>
  events
    .map((e) => ({
      t: ms(e.at),
      kind: e.kind,
      id: e.entityId,
      label: e.label || e.entityId,
      affiliation: e.identity ? identityStatus(e.identity) : undefined,
    }))
    .sort((a, b) => a.t - b.t);

type Seek = { at: number; ticket: number };

type SeekQueue = { kind: "idle" } | { kind: "fetching"; abort: AbortController; next: Seek | null };

/** One stretch away from live. Going live drops it, so a reply that started under an older one is
 * dropped by identity. */
type Rewind = {
  frameApplied: boolean;
  seeks: SeekQueue;
};

const IDLE: SeekQueue = { kind: "idle" };

let rewind: Rewind | null = null;
const openRewind = (): Rewind => (rewind ??= { frameApplied: false, seeks: IDLE });

let latestTicket = 0;

function askFor(at: number): number {
  useHistoryStore.setState({ asked: at });

  return ++latestTicket;
}

function release(ticket: number) {
  if (ticket === latestTicket && useHistoryStore.getState().asked !== null) {
    useHistoryStore.setState({ asked: null });
  }
}

type Player =
  | { kind: "stopped" }
  | {
      kind: "playing";
      timer: ReturnType<typeof setInterval>;
      lastStep: number;
      stream: AbortController | null;
    };

let player: Player = { kind: "stopped" };
let anchorGeneration = 0;

let pollTimer: ReturnType<typeof setTimeout> | null = null;

// when the whole recording's histogram was last asked for
let overviewReadAt = 0;
let rangeFailures = 0;

const dragHeld = () => useHistoryStore.getState().drag.held;

function deferredByDrag(): boolean {
  const { drag } = useHistoryStore.getState();

  if (!drag.held) return false;

  if (!drag.refreshOnRelease) {
    useHistoryStore.setState({ drag: { held: true, refreshOnRelease: true } });
  }

  return true;
}

function requestSlot() {
  let current: AbortController | null = null;
  let startedAt = 0;

  return {
    begin() {
      current?.abort();
      current = new AbortController();
      startedAt = Date.now();

      return current.signal;
    },
    end(signal: AbortSignal) {
      if (current?.signal !== signal) return;

      current = null;
    },
    cancel() {
      current?.abort();
      current = null;
    },
    busy: () => current !== null,
    /** how long the request under way has been waiting, 0 if none is */
    waitedMs: () => (current ? Date.now() - startedAt : 0),
  };
}

const windowRequest = requestSlot();
const lanesRequest = requestSlot();
// what the newest Lanes request asked to keep, answered or still on its way
let lanesKeep: readonly string[] = [];
const stepRequest = requestSlot();
const pickRequest = requestSlot();

// How far each ask for the next or previous event reaches. The engine thins a histogram's events,
// a long window's too, so a near event is looked for in a short read first.
const STEP_SPANS_MS = [60_000, 600_000, 3_600_000, 86_400_000, Infinity];

const PLAYHEAD_RESOLUTION_MS = 1_000;

async function eventBeyond(at: number, dir: 1 | -1, signal: AbortSignal) {
  const { timeline, min } = useHistoryStore.getState();
  const ask = (from: number, until: number) =>
    historyClient.histogram(
      {
        timeline,
        from: timestampFromMs(Math.round(from)),
        until: timestampFromMs(Math.round(until)),
      },
      { signal },
    );

  const earliest = min ?? 0;
  const now = Date.now();

  for (const span of STEP_SPANS_MS) {
    const from = dir > 0 ? at : Math.max(earliest, at - span);
    const until = dir > 0 ? Math.min(now, at + span) : at;
    const events = toMarkers((await ask(from, until)).events);
    const found =
      dir > 0
        ? events.find((m) => m.t >= at + PLAYHEAD_RESOLUTION_MS)
        : events.findLast((m) => m.t <= at - PLAYHEAD_RESOLUTION_MS);

    if (found) return found.t;

    if (dir > 0 ? until === now : from === earliest) break;
  }

  return null;
}

async function stepToEvent(at: number, dir: 1 | -1) {
  const signal = stepRequest.begin();
  const anchor = useHistoryStore.getState().anchor;

  let t: number | null;

  try {
    t = await eventBeyond(at, dir, signal);
  } catch {
    return;
  } finally {
    stepRequest.end(signal);
  }

  if (signal.aborted || useHistoryStore.getState().anchor !== anchor) return;

  if (t !== null) useHistoryStore.getState().seek(t);
  else if (dir > 0) useHistoryStore.getState().goLive();
}

function requestFrame(at: number) {
  const session = openRewind();
  const { seeks } = session;
  const seek = { at, ticket: askFor(at) };

  if (seeks.kind === "fetching") {
    session.seeks = { ...seeks, next: seek };

    if (!dragHeld()) seeks.abort.abort();

    return;
  }

  void fetchFrame(seek);
}

// a paused replay sends the world at the instant, then nothing more
async function snapshotAt(at: number, signal: AbortSignal) {
  const responses = historyClient.replay(
    {
      timeline: useHistoryStore.getState().timeline,
      at: timestampFromMs(Math.round(at)),
      filter: HISTORY_FILTER,
      speed: 0,
    },
    { signal, timeoutMs: SNAPSHOT_TIMEOUT_MS },
  );

  for await (const res of responses) return res;

  throw new Error("the history sent no snapshot");
}

async function fetchFrame({ at, ticket }: Seek) {
  const session = openRewind();
  const abort = new AbortController();
  session.seeks = { kind: "fetching", abort, next: null };

  const ownsQueue = () => {
    const { seeks } = session;

    return session === rewind && seeks.kind === "fetching" && seeks.abort === abort;
  };

  try {
    const res = await snapshotAt(at, abort.signal);

    if (!ownsQueue()) return;

    // the engine serves no instant when nothing is recorded
    if (!res.at) {
      useHistoryStore.getState().goLive();

      return;
    }

    session.frameApplied = true;
    const { entities, applyHistory } = useEntityStore.getState();
    applyHistory(diffHistory(entities, res.entities, ms(res.at)), () => release(ticket));
    clearSeekError();
    showCapped(res.capped);
  } catch (err) {
    if (ownsQueue() && ticket === latestTicket) seekFailed(at, err);
  } finally {
    const { seeks } = session;

    if (ownsQueue() && seeks.kind === "fetching") {
      session.seeks = IDLE;

      if (seeks.next !== null) void fetchFrame(seeks.next);
    }
  }
}

// an unchanged write still runs every subscriber
function clearSeekError() {
  if (useHistoryStore.getState().seekError !== null) useHistoryStore.setState({ seekError: null });
}

function showCapped(snapshotCapped: boolean) {
  if (useHistoryStore.getState().snapshotCapped !== snapshotCapped) {
    useHistoryStore.setState({ snapshotCapped });
  }
}

function seekFailed(at: number, err: unknown) {
  const message = errorMessage(err) || String(err);

  // Nothing historic is on screen (history disabled or unreachable). Stay live rather than show a
  // cursor over the live world.
  if (!rewind?.frameApplied) {
    useHistoryStore.setState({ error: message });
    useHistoryStore.getState().goLive();

    return;
  }

  useHistoryStore.setState({ seekError: { at, reason: message }, asked: null });
}

type PlaybackEvent =
  | { type: "seek"; at: number }
  | { type: "play" }
  | { type: "pause" }
  | { type: "rate"; rate: number };

function nextAnchor(
  anchor: HistoryAnchor | null,
  event: PlaybackEvent,
  now: number,
  rate: number,
  generation: number,
): HistoryAnchor | null {
  switch (event.type) {
    case "seek":
      return { recAt: event.at, wallAt: now, rate, paused: anchor?.paused ?? true, generation };
    case "play":
      return anchor?.paused ? { ...anchor, wallAt: now, paused: false, generation } : anchor;
    case "pause":
      return anchor && !anchor.paused
        ? {
            recAt: playheadAt(anchor, now),
            wallAt: now,
            rate: anchor.rate,
            paused: true,
            generation,
          }
        : anchor;
    case "rate":
      return (
        anchor && {
          recAt: playheadAt(anchor, now),
          wallAt: now,
          rate: event.rate,
          paused: anchor.paused,
          generation,
        }
      );
  }
}

function sendPlayback(event: PlaybackEvent, rate: number = useHistoryStore.getState().speed) {
  const before = useHistoryStore.getState().anchor;
  const after = nextAnchor(before, event, performance.now(), rate, anchorGeneration + 1);

  if (after === before) return after;

  anchorGeneration++;
  useHistoryStore.setState({ anchor: after });
  applyPlayback(after, event);

  return after;
}

function applyPlayback(after: HistoryAnchor | null, event: PlaybackEvent) {
  if (after === null) return;

  if (after.paused) {
    stopPlay();

    if (event.type !== "rate") requestFrame(after.recAt);

    return;
  }

  if (player.kind === "stopped") {
    const timer = setInterval(step, PLAY_TICK_MS);
    player = { kind: "playing", timer, lastStep: performance.now(), stream: null };
  }

  if (dragHeld()) {
    stopReplay();

    if (event.type === "seek") requestFrame(after.recAt);

    return;
  }

  void startReplay(after.recAt, after.rate);
}

/** The instant playback is at now; null while live. */
export function playhead() {
  const { anchor } = useHistoryStore.getState();

  return anchor && playheadAt(anchor, performance.now());
}

/** The instant every timeline's line marks; null while live. */
export function lineAt(): number | null {
  const { anchor, asked } = useHistoryStore.getState();

  return lineInstant(anchor, useEntityStore.getState().historyAt, asked);
}

function step() {
  const { anchor, end, windowId, min, range } = useHistoryStore.getState();

  if (!anchor || anchor.paused || player.kind === "stopped") return stopPlay();

  const now = performance.now();
  const since = Math.max(player.lastStep, anchor.wallAt);
  let playing = anchor;
  player.lastStep = now;

  // After a frozen JS thread, one step plays at most a second rather than jump ahead. The engine
  // played on meanwhile, so its stream is ahead of the clock and starts again from here.
  if (now - since > MAX_STEP_MS) {
    const clamped = playheadAt(anchor, since) + MAX_STEP_MS * anchor.rate;
    playing = sendPlayback({ type: "seek", at: clamped }, anchor.rate) ?? anchor;
  }

  const at = playheadAt(playing, now);

  if (at >= Date.now() - 1000) {
    useHistoryStore.getState().goLive();

    return;
  }

  // played past an old window: move it (once, not every step until loaded)
  if (at > end) {
    const moved = range && rangeAround(range, at);
    const win = windowRange(at, windowId, min, moved);
    useHistoryStore.setState({ range: moved, start: win.from, end: win.to, follows: win.follows });
    void reloadAll();
  }
}

function stopPlay() {
  if (player.kind === "stopped") return;

  clearInterval(player.timer);
  player.stream?.abort();
  player = { kind: "stopped" };
}

function stopReplay() {
  if (player.kind === "stopped") return;

  player.stream?.abort();
  player.stream = null;
}

// The engine plays the world from `at` on. It sends the world there once, then what changed, about
// four times a second.
async function startReplay(at: number, speed: number) {
  const playing = player;

  if (playing.kind === "stopped") return;

  playing.stream?.abort();
  const abort = (playing.stream = new AbortController());
  const session = openRewind();
  const ticket = askFor(at);
  let first = true;

  try {
    const responses = historyClient.replay(
      {
        at: timestampFromMs(Math.round(at)),
        filter: HISTORY_FILTER,
        timeline: useHistoryStore.getState().timeline,
        speed,
      },
      { signal: abort.signal },
    );

    for await (const res of responses) {
      if (abort.signal.aborted || session !== rewind) return;

      const servedAt = res.at ? ms(res.at) : at;
      const { entities, applyHistory } = useEntityStore.getState();
      session.frameApplied = true;

      if (first) {
        applyHistory(diffHistory(entities, res.entities, servedAt), () => release(ticket));
        showCapped(res.capped);
        first = false;
      } else {
        applyHistory(replayedFrame(res.changes, servedAt));
      }

      clearSeekError();

      if (res.live) {
        useHistoryStore.getState().goLive();

        return;
      }
    }

    stopPlaying(abort);
  } catch {
    stopPlaying(abort);
  } finally {
    if (playing.stream === abort) playing.stream = null;
  }
}

// A stream that fails or ends before live stops playing. The paused world shows where it stopped,
// or why it cannot.
function stopPlaying(abort: AbortController) {
  if (!abort.signal.aborted) useHistoryStore.getState().pause();
}

function replayedFrame(changes: readonly EntityChangeEvent[], servedAt: number): HistoryFrame {
  const updated: Entity[] = [];
  const left: string[] = [];

  for (const { entity, t } of changes) {
    if (!entity?.id) continue;

    if (t === EntityChange.EntityChangeExpired) left.push(entity.id);
    else updated.push(entity);
  }

  return { servedAt, updated, left };
}

// a seek, a speed or a timeline needs a new stream
function replayFromPlayhead() {
  const { anchor, drag } = useHistoryStore.getState();

  // a drag seeks with snapshots until it ends
  if (!anchor || anchor.paused || drag.held) return stopReplay();

  void startReplay(playheadAt(anchor, performance.now()), anchor.rate);
}

const demanded = (part: ShownPart) => useHistoryStore.getState().demand[part] > 0;

function poll() {
  if (!demanded("timeline")) {
    void refreshRange();

    return;
  }

  // wait for a slow answer, as asking again would cancel it, but give up on one open for 15 s
  if (windowRequest.busy() && windowRequest.waitedMs() < WINDOW_GIVE_UP_MS) return;

  void useHistoryStore
    .getState()
    .refresh()
    .then(() => {
      if (Date.now() - overviewReadAt >= POLL_MS) void refreshOverview();
    });
}

/**
 * How often the window is read, about 1/500 of its span, so the bars and markers at its right edge
 * lag a few px at most. At most once a second, at least every 5 s.
 */
function pollEvery() {
  if (!demanded("timeline")) return POLL_MS;

  const { start, end } = useHistoryStore.getState();

  return Math.min(POLL_MS, Math.max(MIN_POLL_MS, (end - start) / 500));
}

async function refreshOverview() {
  if (!demanded("overview")) return;

  overviewReadAt = Date.now();
  const { min, timeline } = useHistoryStore.getState();
  const { from, to } = recordedBounds(min, Date.now());

  try {
    const hist = await historyClient.histogram({
      timeline,
      from: timestampFromMs(from),
      until: timestampFromMs(to),
    });

    // the sync switch moved while it was asked: the overview is read again on the other timeline
    if (timeline !== useHistoryStore.getState().timeline) return;

    useHistoryStore.setState({
      overview: {
        from,
        to,
        bucketMs: hist.bucketMs,
        bars: toBars(hist.buckets),
        markers: toMarkers(hist.events),
      },
    });
  } catch {
    // the timeline's own request reports the history unavailable; the overview keeps its last answer
  }
}

// one timer polls the recorder for every timeline and indicator, none while the app is hidden
function pollWhileWanted(now: boolean) {
  if (pollTimer) clearTimeout(pollTimer);
  pollTimer = null;

  if (useHistoryStore.getState().hidden || (!demanded("timeline") && !demanded("indicator")))
    return;

  if (now) poll();
  pollTimer = setTimeout(() => pollWhileWanted(true), pollEvery());
}

function askLanesIfOutdated(asked: TimeWindow & { follows: boolean }, barsChanged = false) {
  if (lanesRequest.busy()) return;

  if (lanesOutdated(asked, useHistoryStore.getState().lanesFor, barsChanged, Date.now())) {
    void loadWindowLanes();
  }
}

const sameBars = (a: readonly HistoryBar[], b: readonly HistoryBar[]) =>
  a.length === b.length && a.every((bar, i) => bar.t === b[i]!.t && bar.changes === b[i]!.changes);

async function loadWindowLanes() {
  // every load reads each recorded change in the window, so only for rows on screen
  if (!demanded("rows")) return;

  const { windowId, min, range, timeline } = useHistoryStore.getState();
  const signal = lanesRequest.begin();
  const { from, to, follows } = windowRange(playhead(), windowId, min, range);
  const selected = useSelectionStore.getState().selectedEntityId;
  const keep = selected ? [selected] : [];
  lanesKeep = keep;

  try {
    const res = await historyClient.lanes(
      {
        timeline,
        from: timestampFromMs(Math.round(from)),
        until: timestampFromMs(Math.round(to)),
        filter: LANE_FILTER,
        limit: MAX_LANES,
        byDetector: true,
        keep,
      },
      { signal },
    );

    if (signal.aborted) return;

    const cut = follows
      ? { spanEnd: Math.round(to), drawUntil: to + pollEvery() + NEXT_LANES_SLACK_MS }
      : null;

    useHistoryStore.setState({
      lanes: {
        rows: laneRows(res, cut),
        capped: res.nextPageToken === "" ? null : { sent: res.lanes.length, total: res.total },
      },
      lanesFor: { from, to, follows, answeredAt: Date.now() },
      lanesError: null,
    });
  } catch (err) {
    if (signal.aborted) return;

    // keep the lanes shown, since an empty lane would read as nothing there
    useHistoryStore.setState({ lanesError: errorMessage(err) || String(err) });
  } finally {
    lanesRequest.end(signal);
  }
}

// the span read around a pressed instant, the engine's floor for a Lanes range
const PICK_SPAN_MS = 10_000;
// entities of one taxonomy alive within that span, more than any detector produces there
const PICK_CHILDREN = 1_000;

async function selectNewestIn(pick: TaxonomyPick) {
  const signal = pickRequest.begin();
  const selectedAtPress = useSelectionStore.getState().selectedEntityId;
  const { detectorId, at } = pick;
  let res: Awaited<ReturnType<typeof historyClient.lanes>>;

  try {
    res = await historyClient.lanes(
      {
        timeline: useHistoryStore.getState().timeline,
        from: timestampFromMs(Math.round(at - PICK_SPAN_MS / 2)),
        until: timestampFromMs(Math.round(at + PICK_SPAN_MS / 2)),
        filter: {
          or: [{ detection: { detector: detectorId } }, { track: { tracker: detectorId } }],
        },
        byDetector: true,
        expand: [detectorId],
        childrenLimit: PICK_CHILDREN,
      },
      { signal },
    );
  } catch {
    return;
  } finally {
    pickRequest.end(signal);
  }

  const { selectedEntityId, select } = useSelectionStore.getState();

  if (signal.aborted || selectedEntityId !== selectedAtPress) return;

  const id = newestAliveIn(res, pick);

  if (id) select(id);
}

/** The taskables of recorder.service that stop and resume recording. */
const RECORDER_STOP_TASK = "recorder.stop";
const RECORDER_RESUME_TASK = "recorder.resume";

/** The recorder's storage, drops and whether it is stopped, as the metrics of the live
 * recorder.service say, also while rewound; null while there are none. */
export function useRecorderStatus() {
  return recorderStatus(useLiveEntity(RECORDER_SERVICE));
}

/** Reads the recorded range alone, to learn whether the history answers. */
async function refreshRange() {
  const range = await askRange().catch(() => null);

  if (range) rangeAnswered(range);
}

async function askRange() {
  try {
    return await historyClient.range({ timeline: useHistoryStore.getState().timeline });
  } catch (err) {
    rangeFailures++;

    // One failed poll (a dropped request, a node restarting) keeps what the recorder said last.
    // The indicator hides only once the recorder stays unreachable.
    if (rangeFailures > 1) useHistoryStore.setState({ available: false });

    throw err;
  }
}

function rangeAnswered(range: HistoryRangeResponse) {
  rangeFailures = 0;
  const min = range.min ? ms(range.min) : null;
  const before = useHistoryStore.getState();

  if (before.min !== min || !before.available) useHistoryStore.setState({ min, available: true });
}

async function reloadAll() {
  await Promise.all([loadWindowLanes(), useHistoryStore.getState().refresh()]);
}

// a zoom or a pan moves the range every frame: one reload a frame at most, never two at once
const rangeReloads = latestPerFrame(reloadAll);

export const useHistoryStore = create<HistoryState & HistoryActions>()((set, get) => ({
  demand: { indicator: 0, timeline: 0, overview: 0, rows: 0 },
  hidden: false,
  anchor: null,
  asked: null,
  timeline: HistoryTimeline.HistoryTimelineFresh,
  speed: 1,
  windowId: DEFAULT_WINDOW,
  range: null,
  overview: null,
  start: Date.now() - windowMs(DEFAULT_WINDOW),
  end: Date.now(),
  follows: true,
  min: null,
  bucketMs: 10_000,
  bars: [],
  barsFor: null,
  markers: [],
  available: null,
  error: null,
  seekError: null,
  snapshotCapped: false,
  drag: FREE,
  lanes: null,
  lanesFor: null,
  openDetectors: [],
  lanesError: null,

  refresh: async () => {
    if (deferredByDrag()) return;

    const signal = windowRequest.begin();

    // the window as far as known, kept should the history be unreachable
    let win = windowRange(playhead(), get().windowId, get().min, get().range);

    askLanesIfOutdated(win);

    try {
      // the range first: the "all" window is made of it
      const range = await askRange();

      if (signal.aborted) return;

      rangeAnswered(range);
      win = windowRange(playhead(), get().windowId, range.min ? ms(range.min) : null, get().range);

      const hist = await historyClient.histogram(
        {
          timeline: get().timeline,
          from: timestampFromMs(Math.round(win.from)),
          until: timestampFromMs(Math.round(win.to)),
        },
        { signal },
      );

      if (signal.aborted) return;

      if (deferredByDrag()) return;

      const bars = toBars(hist.buckets);
      const before = get().barsFor;
      const sameWindow = before?.from === win.from && before.to === win.to;

      if (!win.follows && sameWindow && !sameBars(get().bars, bars)) askLanesIfOutdated(win, true);

      set({
        start: win.from,
        end: win.to,
        follows: win.follows,
        bucketMs: hist.bucketMs,
        bars,
        barsFor: { from: win.from, to: win.to, follows: win.follows },
        markers: toMarkers(hist.events),
        error: null,
      });
    } catch (err) {
      if (!signal.aborted && !dragHeld()) {
        const error = errorMessage(err) || String(err);
        set({ start: win.from, end: win.to, follows: win.follows, error });
      }
    } finally {
      windowRequest.end(signal);
    }
  },

  seek: (at) => {
    const { min, anchor, speed, windowId, range } = get();
    const now = Date.now();
    let t = Math.round(Math.min(at, now));

    if (min !== null) t = Math.max(t, min);

    if (now - t < 1000 && anchor === null) return; // a click at the live edge stays live

    const before = windowRange(playhead(), windowId, min, range, now);
    sendPlayback({ type: "seek", at: t }, speed);

    // the timeline follows a cursor that left it (an import, older history) once a drag is over
    if (t < before.from || t > before.to) {
      if (range) set({ range: rangeAround(range, t, now) });

      if (!deferredByDrag()) void reloadAll();
    }
  },

  goLive: () => {
    stopPlay();

    // a seek after this does not wait for an answer nobody will show
    if (rewind?.seeks.kind === "fetching") rewind.seeks.abort.abort();

    rewind = null;
    const { windowId, min, range } = get();
    const at = playhead();
    const wasOld = at !== null && at < windowRange(null, windowId, min, null).from;

    // live is at the right edge: a range moved into the past comes back to follow now
    const pinned = range !== null && range.end !== null;

    set({
      anchor: null,
      asked: null,
      seekError: null,
      snapshotCapped: false,
      range: pinned ? { span: range.span, end: null } : range,
    });
    useEntityStore.getState().resumeLive();

    if (wasOld || pinned) void reloadAll();
  },

  play: () => {
    const { windowId, min, range } = get();

    // A second into the window. At 1× the playhead keeps its distance from now, and on the edge the
    // drift between the clocks would push it out and move the window off now.
    if (get().anchor === null) {
      get().seek(windowRange(null, windowId, min, range).from + PLAY_FROM_LIVE_INSET_MS);
    }

    // nothing recorded to play, or playing already
    sendPlayback({ type: "play" });
  },

  pause: () => void sendPlayback({ type: "pause" }),

  togglePlay: () => {
    if (get().anchor?.paused === false) get().pause();
    else get().play();
  },

  setSpeed: (speed) => {
    set({ speed });
    sendPlayback({ type: "rate", rate: speed });
  },

  setTimeline: (timeline) => {
    if (timeline === get().timeline) return;

    set({ timeline, barsFor: null, lanesFor: null });
    // what is shown is read again as the other timeline
    const at = playhead();

    if (get().anchor?.paused === false && !dragHeld()) replayFromPlayhead();
    else if (at !== null) requestFrame(at);

    void reloadAll();
    void refreshOverview();
  },

  setWindow: (windowId) => {
    set({ windowId, range: null });
    void reloadAll();
  },

  setRange: (window) => {
    const now = Date.now();
    const range = fitRange(window, get().min, now);
    const shown = windowRange(null, get().windowId, null, range, now);
    set({ range, start: shown.from, end: shown.to, follows: shown.follows });
    // what is under way is for the window before
    windowRequest.cancel();
    lanesRequest.cancel();

    const loaded = get().lanes;

    if (loaded) {
      set({ lanes: { ...loaded, rows: rowsIn(loaded.rows, shown.from, shown.to) } });
    }

    rangeReloads.push(undefined);
  },

  stepEvent: (dir) => {
    // from live, step back from the real now, past the last second that seek treats as live
    void stepToEvent(playhead() ?? Date.now() - 1000, dir);
  },

  selectNewestIn: (pick) => void selectNewestIn(pick),

  setDragging: (dragging) => {
    const before = get().drag;

    if (dragging === before.held) return;

    set({ drag: dragging ? { held: true, refreshOnRelease: false } : FREE });
    // a drag seeks with snapshots, playing goes on in a new stream from where it ended
    replayFromPlayhead();

    if (before.held && before.refreshOnRelease) void get().refresh();
  },

  toggleDetector: (id) => {
    const open = get().openDetectors;

    set({ openDetectors: open.includes(id) ? open.filter((d) => d !== id) : [...open, id] });
  },

  setHidden: (hidden) => {
    set({ hidden });

    // pause and hold: the operator resumes on return
    if (hidden) get().pause();

    pollWhileWanted(!hidden);
  },

  show: (part) => {
    set((s) => ({ demand: { ...s.demand, [part]: s.demand[part] + 1 } }));

    if (get().demand[part] === 1) DEMAND[part].shown();

    let left = false;

    return () => {
      if (left) return;

      left = true;
      set((s) => ({ demand: { ...s.demand, [part]: s.demand[part] - 1 } }));

      if (get().demand[part] === 0) DEMAND[part].left();
    };
  },

  toggleRecording: async () => {
    // REC changes once the recorder's metric does, published within about two seconds
    const paused = recorderStatus(getLiveEntity(RECORDER_SERVICE))?.paused ?? false;

    try {
      await worldClient.runTask({ entityId: paused ? RECORDER_RESUME_TASK : RECORDER_STOP_TASK });
    } catch (err) {
      toast.error(
        `${paused ? "Resuming" : "Stopping"} the recording failed: ${errorMessage(err) || String(err)}`,
      );
    }
  },
}));

let stopFollowingSelection = () => {};

const DEMAND: Record<ShownPart, { shown: () => void; left: () => void }> = {
  indicator: {
    // a running timer asks for the range with its next poll
    shown: () => {
      if (!pollTimer) pollWhileWanted(true);
    },
    left: () => pollWhileWanted(false),
  },
  timeline: {
    shown: () => {
      const { windowId, min, range } = useHistoryStore.getState();
      const win = windowRange(playhead(), windowId, min, range);
      useHistoryStore.setState({ start: win.from, end: win.to, follows: win.follows });
      pollWhileWanted(true);
    },
    left: () => {
      useHistoryStore.getState().pause();
      windowRequest.cancel();
      pollWhileWanted(false);
    },
  },
  overview: {
    // loads at once next to a shown timeline, else with that timeline's first poll
    shown: () => {
      if (demanded("timeline")) void refreshOverview();
    },
    left: () => {},
  },
  rows: {
    shown: () => {
      void loadWindowLanes();
      stopFollowingSelection = useSelectionStore.subscribe((s, before) => {
        const id = s.selectedEntityId;

        if (id === before.selectedEntityId || !id) return;

        if (!lanesKeep.includes(id)) void loadWindowLanes();
      });
    },
    left: () => {
      lanesRequest.cancel();
      stopFollowingSelection();
    },
  },
};

/** Puts the cursor at the end of a history the node replaced, then redraws the timeline. Seek
 * clamps to the recorded start, so that start must come from this answer, not an older one. */
export async function showRecordedEnd() {
  const range = await askRange();

  rangeAnswered(range);

  if (range.max) useHistoryStore.getState().seek(ms(range.max));

  await useHistoryStore.getState().refresh();
}

/** Deletes the recorded history on the node, then shows the live world. */
export async function clearHistory() {
  await historyClient.clear({});
  useHistoryStore.getState().goLive();
  await useHistoryStore.getState().refresh();
}
