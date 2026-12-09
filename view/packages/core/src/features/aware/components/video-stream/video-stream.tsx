import { OverlayChip } from "@hydris/ui/media/overlay-chip";
import { HistoryTimeline } from "@projectqai/proto/history";
import { useState } from "react";
import { View } from "react-native";

import { useHistoryStore } from "../../store/history-store";
import { useOverlayStore } from "../../store/overlay-store";
import { EmbedPane } from "../layout/embed-pane";
import { fmtMs, stalls } from "../panes/sync-label";
import { ConnectionOverlay } from "./connection-overlay";
import type { MediaMode, VideoSource, VideoStreamProps } from "./types";
import { type ReplayAt, useMediaSubscription } from "./use-media-subscription";
import { useStreamLatency } from "./use-sync-status";
import { WebRTCStream } from "./webrtc-stream";

function NoStream() {
  return (
    <View className="relative h-full w-full bg-black">
      <ConnectionOverlay state="failed" error="No stream" />
    </View>
  );
}

// how late this camera is, so that a stall shows which camera holds the others up: how late after
// capture its frames are on this screen where that is known (shownMs), else how late they reach
// the node (streamMs, which alone says whether it stalls the others)
function LatencyMarker({ streamMs, shownMs }: { streamMs: number | null; shownMs: number | null }) {
  const late = streamMs !== null && stalls(streamMs);
  const ms = shownMs ?? streamMs;

  if (ms === null) return null;

  const what = shownMs !== null ? "Capture to screen" : "Camera latency";

  return (
    <View
      accessible
      accessibilityLabel={`${what} ${fmtMs(ms)}${late ? ", too late to keep in step" : ""}`}
    >
      <OverlayChip variant={late ? "destructive" : "default"}>{fmtMs(ms)}</OverlayChip>
    </View>
  );
}

const SOURCE_LABELS: Record<VideoSource["kind"], string> = {
  live: "Live",
  recorded: "Recorded",
};

function SourceMarker({ source }: { source: VideoSource }) {
  return <OverlayChip>{SOURCE_LABELS[source.kind]}</OverlayChip>;
}

export function VideoStream({
  entityId,
  component,
  embedUrl,
  objectFit = "cover",
  cameraEntityId,
}: VideoStreamProps) {
  // One setting for every camera, the sync switch. Synced shows each frame where it was captured,
  // in step with the other cameras: live at the node's one delay, a replay where captured. As
  // received shows each where this node had it: live as it arrives, a replay where accepted.
  const timeline = useHistoryStore((s) =>
    s.timeline === HistoryTimeline.HistoryTimelineAccepted ? "accepted" : "fresh",
  );

  // scrubbing history: the video plays the recording on the world's clock
  const anchor = useHistoryStore((s) => s.anchor);
  const replay: ReplayAt | null = anchor && { ...anchor, timeline };

  // The server draws what is drawn on the video into its pictures, the map's detections switch
  // whether detections are among it. Nothing is drawn over the video here.
  const detectionsOn = useOverlayStore((s) => s.visualization.detections);
  const mode: MediaMode = replay || timeline === "fresh" ? "synced" : "live";

  const media = useMediaSubscription(
    component && !embedUrl ? entityId : null,
    component ?? "",
    mode,
    replay,
    detectionsOn,
  );

  const latency = useStreamLatency(cameraEntityId && component ? entityId : null, component ?? "");
  const [shown, setShown] = useState<number | null>(null);

  // a page that plays itself: live only, nothing recorded to replay
  if (embedUrl) return <EmbedPane url={embedUrl} />;

  if (!component) return <NoStream />;

  return (
    <View className="relative h-full w-full">
      <WebRTCStream media={media} objectFit={objectFit} onDisplayLatency={setShown} />
      <View
        className="absolute bottom-2 left-2 flex-row items-center gap-1"
        pointerEvents="box-none"
      >
        {media.source && media.connectionState === "connected" ? (
          <SourceMarker source={media.source} />
        ) : null}
        {!replay ? <LatencyMarker streamMs={latency} shownMs={shown} /> : null}
      </View>
    </View>
  );
}
