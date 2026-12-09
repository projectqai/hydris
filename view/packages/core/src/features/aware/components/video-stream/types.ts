import type { UseMediaSubscriptionReturn } from "./use-media-subscription";

export type ConnectionState =
  | "idle"
  | "connecting"
  | "connected"
  | "reconnecting"
  | "failed"
  /** replaying an instant the stream was not recorded at */
  | "unrecorded";

// How a camera's frames are timed: "synced" shows every camera at the node's one delay, in step.
// "live" shows each frame as it arrives. Whether the server draws the detections in is apart from
// it (drawDetections).
export type MediaMode = "synced" | "live";

// which timeline a replay is on: frames placed by when they happened (fresh: synced) or by when
// this node accepted them (as received)
export type MediaTimeline = "fresh" | "accepted";

// replaying the recording from instant `at` (unix ms): held there while paused, else played at
// `rate` times the recorded pace. Each position the operator chooses has a new generation.
export type MediaReplay = {
  at: number;
  paused: boolean;
  rate: number;
  generation: number;
  timeline?: MediaTimeline;
};

// A subscription is live or synced, or a replay of the recording: with the recorded detections
// drawn in ("replay"), or as recorded ("replay-live").
export type MediaReplayKind = "replay" | "replay-live";

// a live subscription, by its timing and whether detections are drawn in: synced (drawn), aligned
// (in step, not drawn), live (not drawn), live-drawn
export type MediaLiveKind = "synced" | "aligned" | "live" | "live-drawn";

export type MediaSubKind = MediaLiveKind | MediaReplayKind;

// the kind of subscription for a timing, whether detections are drawn in, and whether it replays
export function subKind(
  mode: MediaMode,
  drawDetections: boolean,
  replaying: boolean,
): MediaSubKind {
  if (replaying) return drawDetections ? "replay" : "replay-live";

  if (mode === "synced") return drawDetections ? "synced" : "aligned";

  return drawDetections ? "live-drawn" : "live";
}

export type VideoSource = { kind: "live" } | { kind: "recorded" };

export type VideoStreamProps = {
  // the entity carrying the stream: the camera or one of its stream entities (CameraFeed.entityId)
  entityId: string;
  // the component of it played; undefined when it has no stream
  component: string | undefined;
  // a web page to embed instead of the media session, see CameraFeed.embedUrl
  embedUrl?: string;
  objectFit?: "contain" | "cover";
  cameraEntityId?: string;
};

export type StreamComponentProps = {
  media: UseMediaSubscriptionReturn;
  objectFit?: "contain" | "cover";
  // how late after capture its frames are shown on this screen, ms (display-latency.ts), as it
  // changes; null when it cannot be told. Not every platform tells it.
  onDisplayLatency?: (ms: number | null) => void;
};
