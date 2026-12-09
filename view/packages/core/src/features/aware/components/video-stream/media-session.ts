// One shared WebRTC session per app: a single RTCPeerConnection with a "control" data channel that
// subscribes and unsubscribes camera streams. The server adds one sendonly video track per
// subscription (its msid is the sub id) and renegotiates by sending offers on the control channel.
//
// A subscription asks for a mode. "synced" (the default) plays every camera at the node's one
// delay, in step. "live" plays frames as they arrive, with no delay (its state has no delay_ms).
// The server says which it does. Whether it draws the detections into the pictures is asked apart
// from the mode (draw_detections).
//
// A replay subscription plays the recording from an instant instead, with its recorded detections
// drawn in or as recorded, on the timeline asked for. Seek moves it. The session sends each
// generation of a position once, however close to where the server plays: the map shows that
// position. A switch to the other timeline is sent too, even in place: it places every frame
// elsewhere.
//
// A lost session opens again after a backoff. A subscription that plays without a picture, or that
// the server says failed, subscribes again after a backoff of its own. One that waits too long to
// play shows as failed, with Retry, while it keeps trying. After a refused session (4xx) the session
// waits for Retry.

import { errorMessage } from "../../../../lib/api/error-message";
import { type Backoff, createBackoff } from "../../../../lib/backoff";
import { type HistoryAnchor, playheadAt } from "../../utils/history-anchor";
import type {
  ConnectionState,
  MediaMode,
  MediaReplay,
  MediaReplayKind,
  MediaSubKind,
  MediaTimeline,
  VideoSource,
} from "./types";

export type MediaSubscriptionSnapshot = {
  stream: MediaStream | null;
  // what receives the stream's track: it tells when the frames were captured
  receiver: RTCRtpReceiver | null;
  connectionState: ConnectionState;
  error: string | null;
  source: VideoSource | null;
  // how the server plays it, once playing
  mode: MediaMode | null;
  // how much later than capture it is shown, ms
  delayMs: number | null;
};

type ServerMessage =
  | { op: "offer"; sdp: string }
  | {
      op: "state";
      sub: string;
      state: "pending" | "playing" | "ended" | "error" | "gap";
      error?: string;
      mode?: MediaMode;
      delay_ms?: number;
    };

type ClientMessage =
  | {
      op: "subscribe";
      sub: string;
      entity: string;
      component: string;
      mode: MediaMode;
      draw_detections: boolean;
      at?: number;
      paused?: boolean;
      rate?: number;
      timeline?: MediaTimeline;
    }
  | {
      op: "seek";
      sub: string;
      at: number;
      paused: boolean;
      rate: number;
      timeline?: MediaTimeline;
    }
  | { op: "unsubscribe"; sub: string }
  | { op: "answer"; sdp: string };

export type MediaSessionDeps = {
  baseUrl: string;
  RTCPeerConnection: typeof globalThis.RTCPeerConnection;
  RTCSessionDescription: typeof globalThis.RTCSessionDescription;
  fetch?: typeof globalThis.fetch;
  // keep a subscription alive this long after its last user leaves, so remounting views don't churn
  graceMs?: number;
  iceGatheringTimeoutMs?: number;
  backoff?: { initialMs: number; maxMs: number };
};

// Kind defaults to "synced". Synced, live and replay subscriptions of a component are separate.
// acquire takes where a replay subscription starts, and seek moves it.
export type MediaSession = {
  acquire(entityId: string, component: string, kind?: MediaSubKind, replay?: MediaReplay): void;
  release(entityId: string, component: string, kind?: MediaSubKind): void;
  // a released subscription goes now instead of after the grace
  endGrace(entityId: string, component: string, kind?: MediaSubKind): void;
  retry(entityId: string, component: string, kind?: MediaSubKind): void;
  // the view shows a picture of the subscription's stream
  frame(entityId: string, component: string, kind?: MediaSubKind): void;
  seek(entityId: string, component: string, replay: MediaReplay, kind?: MediaReplayKind): void;
  getSnapshot(entityId: string, component: string, kind?: MediaSubKind): MediaSubscriptionSnapshot;
  watch(entityId: string, component: string, listener: () => void, kind?: MediaSubKind): () => void;
  // closes the session but keeps every subscription; resume subscribes them again, a replay where
  // it plays now
  suspend(): void;
  resume(): void;
  // the delay synced live cameras play at, one for the whole node (the server's playout delay):
  // the largest any live synced subscription reports; null while none plays synced
  syncDelay(): number | null;
  // the live (not replayed) streams played now, as "entity\u0000component" keys sorted and joined
  // by "\n": a value that only changes when they do
  liveStreams(): string;
  watchSync(listener: () => void): () => void;
  // for tests and debugging: tears everything down at once
  close(): void;
};

type Timer = ReturnType<typeof setTimeout> | undefined;

type Subscription = {
  key: string;
  entityId: string;
  component: string;
  mode: MediaMode;
  // the server draws the detections in, apart from how frames are timed
  draw: boolean;
  // replay subscriptions: where it plays from since it was handed over, and the generation and
  // timeline the server was told last
  replay: ReplayAnchor | null;
  told: { generation: number; timeline: MediaTimeline | undefined } | null;
  refs: number;
  subId: string | null;
  hasFrame: boolean;
  // subscribing again after no picture came
  backoff: Backoff;
  releaseTimer: Timer;
  giveUpTimer: Timer;
  noVideoTimer: Timer;
  retryTimer: Timer;
  snapshot: MediaSubscriptionSnapshot;
};

type Session = {
  pc: RTCPeerConnection;
  dc: RTCDataChannel;
  open: boolean;
  offerChain: Promise<void>;
};

export const IDLE_SNAPSHOT: MediaSubscriptionSnapshot = Object.freeze({
  stream: null,
  receiver: null,
  connectionState: "idle",
  error: null,
  source: null,
  mode: null,
  delayMs: null,
});

const LIVE: VideoSource = Object.freeze({ kind: "live" });
const RECORDED: VideoSource = Object.freeze({ kind: "recorded" });

const subKey = (entityId: string, component: string, kind: MediaSubKind = "synced") =>
  `${entityId}\u0000${component}\u0000${kind}`;

// waiting this long to play shows as failed; the session replaces an attempt that takes this long
const GIVE_UP_MS = 15_000;
const NO_VIDEO_MS = 10_000;
const NO_VIDEO = "No video received";
const CONNECTION_LOST = "Connection lost";

let subCounter = 0;
const newSubId = () => `s${Date.now().toString(36)}-${(subCounter++).toString(36)}`;

function isServerMessage(value: unknown): value is ServerMessage {
  return typeof value === "object" && value !== null && "op" in value;
}

type ReplayAnchor = HistoryAnchor & { timeline: MediaTimeline | undefined };

// a replay's `at` is where it plays at the performance.now() it is handed over
const anchorOf = ({ at, paused, rate, generation, timeline }: MediaReplay): ReplayAnchor => ({
  recAt: at,
  wallAt: performance.now(),
  rate,
  paused,
  generation,
  timeline,
});

export function createMediaSession(deps: MediaSessionDeps): MediaSession {
  const {
    baseUrl,
    RTCPeerConnection,
    RTCSessionDescription,
    graceMs = 5000,
    iceGatheringTimeoutMs = 2000,
  } = deps;

  const doFetch = deps.fetch ?? ((...args: Parameters<typeof fetch>) => fetch(...args));
  const sessionUrl = `${baseUrl.replace(/\/+$/, "")}/media/session`;

  const newBackoff = () =>
    createBackoff(deps.backoff?.initialMs ?? 250, deps.backoff?.maxMs ?? 5000);

  const backoff = newBackoff();

  const subs = new Map<string, Subscription>();
  const subsById = new Map<string, Subscription>();
  const listeners = new Map<string, Set<() => void>>();
  const syncListeners = new Set<() => void>();

  let session: Session | null = null;
  // bumped whenever the current session attempt is abandoned
  let generation = 0;
  let reconnectTimer: Timer;
  let attemptTimer: Timer;
  let abort: AbortController | null = null;
  // why the server refused the session; it stays refused until Retry
  let refused: string | null = null;
  let suspended = false;

  const notify = (key: string) => {
    listeners.get(key)?.forEach((l) => l());
    syncListeners.forEach((l) => l());
  };

  const update = (sub: Subscription, patch: Partial<MediaSubscriptionSnapshot>) => {
    const next = { ...sub.snapshot, ...patch };

    if (next.stream !== sub.snapshot.stream) sub.hasFrame = false;

    if (
      next.stream !== sub.snapshot.stream ||
      next.connectionState !== sub.snapshot.connectionState ||
      next.error !== sub.snapshot.error ||
      next.source !== sub.snapshot.source ||
      next.mode !== sub.snapshot.mode ||
      next.delayMs !== sub.snapshot.delayMs
    ) {
      sub.snapshot = next;
      notify(sub.key);
    }

    syncTimers(sub);
  };

  // the timers follow the state: waiting to play gives up, playing waits for a picture
  const syncTimers = (sub: Subscription) => {
    const { connectionState } = sub.snapshot;

    // a suspended session does not try, so it has nothing to give up on
    if (suspended || (connectionState !== "connecting" && connectionState !== "reconnecting")) {
      clearTimeout(sub.giveUpTimer);
      sub.giveUpTimer = undefined;
    } else if (!sub.giveUpTimer) {
      sub.giveUpTimer = setTimeout(() => giveUp(sub), GIVE_UP_MS);
    }

    if (connectionState !== "connected" || sub.hasFrame) {
      clearTimeout(sub.noVideoTimer);
      sub.noVideoTimer = undefined;
    } else if (!sub.noVideoTimer) {
      sub.noVideoTimer = setTimeout(() => noVideo(sub), NO_VIDEO_MS);
    }
  };

  const giveUp = (sub: Subscription) => {
    sub.giveUpTimer = undefined;
    // subscribed, the session is up: only the picture is missing
    const error = sub.snapshot.error ?? (sub.subId ? NO_VIDEO : null);

    update(sub, { connectionState: "failed", error });
  };

  const noVideo = (sub: Subscription) => {
    sub.noVideoTimer = undefined;
    unsubscribe(sub);
    update(sub, { stream: null, connectionState: "failed", error: NO_VIDEO });
    sub.retryTimer = setTimeout(() => subscribe(sub), sub.backoff.next());
  };

  // Retry: connecting, and giving up only after another GIVE_UP_MS
  const restart = (sub: Subscription, patch: Partial<MediaSubscriptionSnapshot> = {}) => {
    clearTimeout(sub.giveUpTimer);
    sub.giveUpTimer = undefined;
    update(sub, { ...patch, connectionState: "connecting", error: null });
  };

  // a message the server did not get leaves it out of step with us
  const send = (msg: ClientMessage) => {
    if (!session?.open) return;

    try {
      session.dc.send(JSON.stringify(msg));
    } catch {
      handleSessionLost(CONNECTION_LOST);
    }
  };

  const subscribe = (sub: Subscription) => {
    clearTimeout(sub.retryTimer);
    sub.retryTimer = undefined;
    unsubscribe(sub);

    if (!session?.open) return;

    const id = newSubId();
    sub.subId = id;
    subsById.set(id, sub);

    if (sub.replay) {
      const r = sub.replay;
      sub.told = { generation: r.generation, timeline: r.timeline };
      send({
        op: "subscribe",
        sub: id,
        entity: sub.entityId,
        component: sub.component,
        mode: sub.mode,
        draw_detections: sub.draw,
        // the map played on since the position was handed over
        at: playheadAt(r, performance.now()),
        paused: r.paused,
        rate: r.rate,
        timeline: r.timeline,
      });

      return;
    }

    send({
      op: "subscribe",
      sub: id,
      entity: sub.entityId,
      component: sub.component,
      mode: sub.mode,
      draw_detections: sub.draw,
    });
  };

  const unsubscribe = (sub: Subscription) => {
    if (!sub.subId) return;
    subsById.delete(sub.subId);
    send({ op: "unsubscribe", sub: sub.subId });
    sub.subId = null;
  };

  const teardown = () => {
    generation++;
    abort?.abort();
    abort = null;
    clearTimeout(reconnectTimer);
    reconnectTimer = undefined;
    clearTimeout(attemptTimer);
    attemptTimer = undefined;
    const s = session;
    session = null;
    subsById.clear();

    for (const sub of subs.values()) sub.subId = null;

    if (!s) return;

    try {
      s.dc.close();
    } catch {
      // already closed
    }

    s.pc.getReceivers().forEach((r) => r.track?.stop());
    s.pc.close();
  };

  const handleSessionLost = (error: string) => {
    teardown();

    if (subs.size === 0) return;

    for (const sub of subs.values()) {
      // one shown as failed stays so while it keeps trying
      const state = sub.snapshot.connectionState === "failed" ? "failed" : "reconnecting";

      update(sub, { stream: null, connectionState: state, error });
    }

    const delay = backoff.next();
    reconnectTimer = setTimeout(() => {
      reconnectTimer = undefined;
      void connect();
    }, delay);
  };

  const handleSessionRefused = (error: string) => {
    teardown();
    refused = error;

    for (const sub of subs.values()) {
      update(sub, { stream: null, connectionState: "failed", error });
    }
  };

  const handleMessage = (s: Session, raw: unknown) => {
    if (typeof raw !== "string") return;
    let msg: unknown;

    try {
      msg = JSON.parse(raw);
    } catch {
      return;
    }

    if (!isServerMessage(msg)) return;

    if (msg.op === "offer") {
      const sdp = msg.sdp;
      s.offerChain = s.offerChain
        .then(async () => {
          if (session !== s) return;
          await s.pc.setRemoteDescription(new RTCSessionDescription({ type: "offer", sdp }));
          const answer = await s.pc.createAnswer();
          await s.pc.setLocalDescription(answer);

          if (session !== s) return;
          send({ op: "answer", sdp: s.pc.localDescription?.sdp ?? answer.sdp ?? "" });
        })
        .catch((err: unknown) => {
          if (session !== s) return;
          handleSessionLost(errorMessage(err) || "Renegotiation failed");
        });

      return;
    }

    if (msg.op === "state") {
      const sub = subsById.get(msg.sub);

      if (!sub) return;

      switch (msg.state) {
        case "pending":
          // what subscribing showed, a failure included, stays until it plays
          break;
        case "playing": {
          const mode = msg.mode ?? null;
          update(sub, {
            connectionState: "connected",
            error: null,
            mode,
            delayMs: msg.delay_ms ?? null,
          });
          break;
        }

        case "gap":
          // the replay's instant was not recorded: no picture until a seek
          update(sub, { connectionState: "unrecorded", error: null });
          break;
        case "ended":
        case "error": {
          subsById.delete(msg.sub);
          sub.subId = null;
          const error = msg.error || (msg.state === "ended" ? "Stream ended" : "Stream error");

          // a replay ends where the recording does and stays so until a seek or Retry
          if (msg.state === "ended" && sub.replay) {
            update(sub, { stream: null, connectionState: "failed", error });
            break;
          }

          // a camera that dropped or whose producer restarted comes back, so subscribe again, as a
          // lost session opens again
          const state = sub.snapshot.connectionState === "failed" ? "failed" : "reconnecting";

          update(sub, { stream: null, connectionState: state, error });
          sub.retryTimer = setTimeout(() => subscribe(sub), sub.backoff.next());
          break;
        }
      }
    }
  };

  const waitForIceGathering = (pc: RTCPeerConnection) =>
    new Promise<void>((resolve) => {
      if (pc.iceGatheringState === "complete") {
        resolve();

        return;
      }

      const done = () => {
        clearTimeout(timer);
        pc.removeEventListener("icegatheringstatechange", onChange);
        resolve();
      };

      const onChange = () => {
        if (pc.iceGatheringState === "complete") done();
      };

      const timer = setTimeout(done, iceGatheringTimeoutMs);
      pc.addEventListener("icegatheringstatechange", onChange);
    });

  const connect = async () => {
    if (session || subs.size === 0 || suspended) return;
    clearTimeout(reconnectTimer);
    reconnectTimer = undefined;
    const gen = ++generation;
    const controller = new AbortController();
    abort = controller;
    // teardown() bumps the generation, closes the pc and aborts the POST
    const stale = () => gen !== generation;
    // an attempt can hang without failing: a POST that never answers, ICE that stays in checking
    attemptTimer = setTimeout(() => handleSessionLost(CONNECTION_LOST), GIVE_UP_MS);

    try {
      const pc = new RTCPeerConnection({ iceServers: [] });
      // the data channel must exist before the offer so it carries an application m-line
      const dc = pc.createDataChannel("control", { ordered: true });
      const s: Session = { pc, dc, open: false, offerChain: Promise.resolve() };
      session = s;

      pc.addEventListener("track", (event: RTCTrackEvent) => {
        if (session !== s) return;
        // the server sets the msid to the sub id
        const stream = event.streams[0];
        const sub = stream && subsById.get(stream.id);

        if (sub) update(sub, { stream, receiver: event.receiver });
      });

      pc.addEventListener("connectionstatechange", () => {
        if (session !== s) return;
        const state = pc.connectionState;

        if (state === "failed" || state === "closed") handleSessionLost("Connection lost");
      });

      dc.addEventListener("open", () => {
        if (session !== s) return;

        s.open = true;
        clearTimeout(attemptTimer);
        attemptTimer = undefined;
        backoff.reset();

        for (const sub of subs.values()) {
          update(sub, { connectionState: "connecting", error: null });
          subscribe(sub);

          // subscribe could not send: the session is gone
          if (session !== s) return;
        }
      });

      dc.addEventListener("close", () => {
        if (session !== s) return;
        handleSessionLost("Control channel closed");
      });

      dc.addEventListener("message", (event: MessageEvent) => handleMessage(s, event.data));

      const offer = await pc.createOffer();
      await pc.setLocalDescription(offer);

      if (stale()) return;

      await waitForIceGathering(pc);

      if (stale()) return;

      const response = await doFetch(sessionUrl, {
        method: "POST",
        headers: { "Content-Type": "application/sdp" },
        body: pc.localDescription?.sdp ?? offer.sdp,
        signal: controller.signal,
      });

      if (stale()) return;

      if (response.status >= 400 && response.status < 500) {
        const reason = (await response.text()).trim();

        if (stale()) return;

        handleSessionRefused(`Could not play video: ${reason || `refused (${response.status})`}`);

        return;
      }

      if (!response.ok) throw new Error(`Media session error: ${response.status}`);

      const answer = await response.text();

      if (stale()) return;

      await pc.setRemoteDescription(new RTCSessionDescription({ type: "answer", sdp: answer }));
    } catch (err) {
      if (stale()) return;
      handleSessionLost(errorMessage(err) || "Connection failed");
    } finally {
      if (abort === controller) abort = null;
    }
  };

  const removeSub = (sub: Subscription) => {
    clearTimeout(sub.releaseTimer);
    sub.releaseTimer = undefined;
    clearTimeout(sub.retryTimer);
    sub.retryTimer = undefined;
    unsubscribe(sub);
    subs.delete(sub.key);
    update(sub, IDLE_SNAPSHOT);

    if (subs.size === 0) {
      teardown();
      backoff.reset();
    }
  };

  return {
    acquire(entityId, component, kind = "synced", replay) {
      const key = subKey(entityId, component, kind);
      let sub = subs.get(key);

      if (sub) {
        sub.refs++;
        clearTimeout(sub.releaseTimer);
        sub.releaseTimer = undefined;

        return;
      }

      sub = {
        key,
        entityId,
        component,
        mode:
          kind === "live" || kind === "live-drawn" || kind === "replay-live" ? "live" : "synced",
        draw: kind === "synced" || kind === "live-drawn" || kind === "replay",
        replay:
          kind === "replay" || kind === "replay-live"
            ? anchorOf(replay ?? { at: Date.now(), paused: true, rate: 1, generation: 0 })
            : null,
        told: null,
        refs: 1,
        subId: null,
        hasFrame: false,
        backoff: newBackoff(),
        releaseTimer: undefined,
        giveUpTimer: undefined,
        noVideoTimer: undefined,
        retryTimer: undefined,
        snapshot: IDLE_SNAPSHOT,
      };
      subs.set(key, sub);
      const source = sub.replay ? RECORDED : LIVE;

      if (refused) {
        update(sub, { connectionState: "failed", error: refused, source });

        return;
      }

      update(sub, {
        connectionState: session || !reconnectTimer ? "connecting" : "reconnecting",
        source,
      });

      if (session?.open) subscribe(sub);
      // during the backoff the next attempt subscribes it
      else if (!session && !reconnectTimer) void connect();
    },

    release(entityId, component, kind) {
      const sub = subs.get(subKey(entityId, component, kind));

      if (!sub || sub.refs === 0) return;

      sub.refs--;

      if (sub.refs > 0) return;

      clearTimeout(sub.releaseTimer);
      sub.releaseTimer = setTimeout(() => removeSub(sub), graceMs);
    },

    endGrace(entityId, component, kind) {
      const sub = subs.get(subKey(entityId, component, kind));

      if (sub?.refs === 0) removeSub(sub);
    },

    seek(entityId, component, replay, kind = "replay") {
      const sub = subs.get(subKey(entityId, component, kind));

      if (!sub) return;

      sub.replay = anchorOf(replay);

      if (!sub.subId || !session?.open) return; // subscribing sends where it is

      const { at, paused, rate, generation, timeline } = replay;

      // Every view of the subscription hands over each position, the first right after subscribing.
      // The other timeline places every frame elsewhere, so it is sent even in place.
      if (
        sub.told?.generation === generation &&
        (sub.told.timeline ?? "fresh") === (timeline ?? "fresh")
      ) {
        return;
      }

      sub.told = { generation, timeline };
      send({ op: "seek", sub: sub.subId, at, paused, rate, timeline });
    },

    retry(entityId, component, kind) {
      const sub = subs.get(subKey(entityId, component, kind));

      if (!sub) return;

      refused = null;
      backoff.reset();
      sub.backoff.reset();

      if (session?.open) {
        restart(sub, { stream: null });
        subscribe(sub);

        return;
      }

      // no session, or an attempt still running: start over now
      teardown();

      for (const s of subs.values()) restart(s);
      void connect();
    },

    frame(entityId, component, kind) {
      const sub = subs.get(subKey(entityId, component, kind));

      if (!sub?.snapshot.stream) return;

      sub.hasFrame = true;
      sub.backoff.reset();
      // Pictures can come before the server says it plays. One still shown from before an
      // unrecorded instant says nothing.
      update(
        sub,
        sub.snapshot.connectionState === "unrecorded"
          ? {}
          : { connectionState: "connected", error: null },
      );
    },

    getSnapshot(entityId, component, kind) {
      return subs.get(subKey(entityId, component, kind))?.snapshot ?? IDLE_SNAPSHOT;
    },

    watch(entityId, component, listener, kind) {
      const key = subKey(entityId, component, kind);
      let set = listeners.get(key);

      if (!set) {
        set = new Set();
        listeners.set(key, set);
      }

      set.add(listener);

      return () => {
        set.delete(listener);

        if (set.size === 0) listeners.delete(key);
      };
    },

    suspend() {
      suspended = true;
      teardown();

      for (const sub of subs.values()) {
        clearTimeout(sub.retryTimer);
        sub.retryTimer = undefined;

        // a refused one waits for Retry, suspended or not
        if (!refused) update(sub, { stream: null, connectionState: "reconnecting", error: null });
      }
    },

    resume() {
      if (!suspended) return;

      suspended = false;

      if (refused) return;

      for (const sub of subs.values()) restart(sub);
      void connect();
    },

    syncDelay() {
      let delay: number | null = null;

      for (const sub of subs.values()) {
        if (sub.replay || sub.snapshot.mode !== "synced" || sub.snapshot.delayMs == null) continue;

        delay = Math.max(delay ?? 0, sub.snapshot.delayMs);
      }

      return delay;
    },

    liveStreams() {
      return liveStreamsKey([...subs.values()].filter((sub) => !sub.replay && sub.refs > 0));
    },

    watchSync(listener) {
      syncListeners.add(listener);

      return () => {
        syncListeners.delete(listener);
      };
    },

    close() {
      for (const sub of [...subs.values()]) {
        sub.refs = 0;
        removeSub(sub);
      }

      teardown();
    },
  };
}

export function liveStreamsKey(streams: { entityId: string; component: string }[]): string {
  const keys = new Set(streams.map((s) => `${s.entityId}\u0000${s.component}`));

  return [...keys].sort().join("\n");
}

export type HeldSubscription = { entityId: string; component: string; kind: MediaSubKind };

// A view's acquire effect. The grace keeps a subscription for a view that may mount again. A view
// that only changed kind lets its old one go at once: the server caps how many subscriptions a
// session holds.
export function holdSubscription(
  media: MediaSession,
  // what the view held on its last run
  view: { current: HeldSubscription | null },
  entityId: string,
  component: string,
  kind: MediaSubKind,
  replay?: MediaReplay,
): () => void {
  // acquire first: the session closes once it holds no subscription
  media.acquire(entityId, component, kind, replay);
  const last = view.current;
  view.current = { entityId, component, kind };

  if (last?.entityId === entityId && last.component === component && last.kind !== kind) {
    media.endGrace(entityId, component, last.kind);
  }

  return () => media.release(entityId, component, kind);
}
