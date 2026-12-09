import { useEffect, useEffectEvent, useRef, useSyncExternalStore } from "react";

import { baseUrl } from "../../../../lib/api/world-client";
import { useHistoryStore } from "../../store/history-store";
import { type HistoryAnchor, playheadAt } from "../../utils/history-anchor";
import {
  createMediaSession,
  type HeldSubscription,
  holdSubscription,
  IDLE_SNAPSHOT,
  type MediaSession,
} from "./media-session";
import { RTCPeerConnection, RTCSessionDescription } from "./rtc";
import { createSeekGate, type SeekGate } from "./seek-gate";
import {
  type ConnectionState,
  type MediaMode,
  type MediaReplay,
  type MediaTimeline,
  subKind,
  type VideoSource,
} from "./types";

let session: MediaSession | null = null;

// lazily created so importing this module never touches WebRTC globals
export function getMediaSession(): MediaSession {
  session ??= createMediaSession({ baseUrl, RTCPeerConnection, RTCSessionDescription });

  return session;
}

export type UseMediaSubscriptionReturn = {
  stream: MediaStream | null;
  receiver: RTCRtpReceiver | null;
  connectionState: ConnectionState;
  error: string | null;
  source: VideoSource | null;
  mode: MediaMode | null;
  delayMs: number | null;
  retry: () => void;
  frame: () => void;
};

const noop = () => () => {};

// where the recording plays, and on which timeline
export type ReplayAt = HistoryAnchor & { timeline?: MediaTimeline };

function replayNow(replay: ReplayAt): MediaReplay {
  const { paused, rate, generation, timeline } = replay;

  return { at: playheadAt(replay, performance.now()), paused, rate, generation, timeline };
}

export function useMediaSubscription(
  entityId: string | null | undefined,
  component: string,
  mode: MediaMode = "synced",
  replay?: ReplayAt | null,
  drawDetections = true,
): UseMediaSubscriptionReturn {
  const kind = subKind(mode, drawDetections, !!replay);
  // where the replay starts: read when acquiring, not a reason to acquire again
  const startAt = useEffectEvent(() => (replay ? replayNow(replay) : undefined));
  const held = useRef<HeldSubscription | null>(null);
  useEffect(() => {
    if (!entityId) return;

    return holdSubscription(getMediaSession(), held, entityId, component, kind, startAt());
  }, [entityId, component, kind]);

  // Every seek restarts the replayed video at a keyframe, so a drag sends at most one every 250 ms
  // and its end the exact instant.
  const scrubbing = useHistoryStore((s) => s.drag.held);
  const seekKind = kind === "replay-live" ? kind : "replay";
  const gate = useRef<SeekGate<MediaReplay> | null>(null);

  useEffect(() => {
    if (!entityId) return;

    const own = createSeekGate<MediaReplay>((want) =>
      getMediaSession().seek(entityId, component, want, seekKind),
    );

    gate.current = own;

    return () => {
      own.dispose();

      if (gate.current === own) gate.current = null;
    };
  }, [entityId, component, seekKind]);

  // Only a seek, pause, play or rate change replaces the anchor (a new generation), and a switch of
  // the timeline the replay. Between them the server plays on by itself and hears nothing of each
  // playback step.
  useEffect(() => {
    if (!entityId || !replay) return;

    gate.current?.push(replayNow(replay), scrubbing);
  }, [entityId, component, replay, seekKind, scrubbing]);

  const snapshot = useSyncExternalStore(
    entityId ? (listener) => getMediaSession().watch(entityId, component, listener, kind) : noop,
    () => (entityId ? getMediaSession().getSnapshot(entityId, component, kind) : IDLE_SNAPSHOT),
  );

  return {
    stream: snapshot.stream,
    receiver: snapshot.receiver,
    connectionState: snapshot.connectionState,
    error: snapshot.error,
    source: snapshot.source,
    mode: snapshot.mode,
    delayMs: snapshot.delayMs,
    retry: () => {
      if (entityId) getMediaSession().retry(entityId, component, kind);
    },
    frame: () => {
      if (entityId) getMediaSession().frame(entityId, component, kind);
    },
  };
}

const watchSync = (listener: () => void) => getMediaSession().watchSync(listener);

export function useSyncDelay(): number | null {
  return useSyncExternalStore(watchSync, () => getMediaSession().syncDelay());
}

export function useLiveStreams(): string {
  return useSyncExternalStore(watchSync, () => getMediaSession().liveStreams());
}
