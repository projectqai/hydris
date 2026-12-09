import { useEffect, useEffectEvent, useRef } from "react";

import { ConnectionOverlay } from "./connection-overlay";
import { captureSourceOf, captureTimeOf, median } from "./display-latency";
import type { StreamComponentProps } from "./types";

// what a browser says of a frame it shows
type ShownFrame = Parameters<Parameters<HTMLVideoElement["requestVideoFrameCallback"]>[0]>[1];

// the frames the display latency is the median of, and how often it is reported, ms
const LATENCY_FRAMES = 30;
const LATENCY_REPORT_MS = 500;

export function WebRTCStream({
  media,
  objectFit = "cover",
  onDisplayLatency,
}: StreamComponentProps) {
  const videoRef = useRef<HTMLVideoElement>(null);
  const { stream, receiver, connectionState, error, retry } = media;
  const onFrame = useEffectEvent(() => media.frame());
  const report = useEffectEvent((ms: number | null) => onDisplayLatency?.(ms));

  // how late after capture each frame shown is on the screen: when it is to be displayed, less
  // when it was captured (its RTP timestamp, on the capture times the stream carries)
  useEffect(() => {
    const video = videoRef.current;

    if (!video || !stream || !receiver || !("requestVideoFrameCallback" in video)) return;

    const recent: number[] = [];
    let reported = 0;
    let handle = 0;
    const onVideoFrame = (_now: number, frame: ShownFrame) => {
      const source = captureSourceOf(receiver);

      if (source && frame.rtpTimestamp !== undefined) {
        const shown = performance.timeOrigin + frame.expectedDisplayTime;
        const ms = shown - captureTimeOf(frame.rtpTimestamp, source);

        // a clock far off between this machine and the camera's says nothing
        if (ms >= 0 && ms < 10_000) {
          recent.push(ms);
          if (recent.length > LATENCY_FRAMES) recent.shift();
        }
      }
      if (recent.length && frame.expectedDisplayTime - reported >= LATENCY_REPORT_MS) {
        reported = frame.expectedDisplayTime;
        report(Math.round(median(recent)));
      }
      handle = video.requestVideoFrameCallback(onVideoFrame);
    };

    handle = video.requestVideoFrameCallback(onVideoFrame);

    return () => {
      video.cancelVideoFrameCallback(handle);
      report(null);
    };
  }, [stream, receiver]);

  useEffect(() => {
    const video = videoRef.current;

    if (!video || !stream) return;

    video.srcObject = stream;

    // a picture is there once the video has a size: loadeddata fires once
    // per stream, so a picture that comes later (a replay's, after a seek)
    // is seen by its resize
    const handleVideo = () => {
      if (video.videoWidth) onFrame();
    };
    const events = ["loadeddata", "resize", "playing"] as const;

    for (const e of events) video.addEventListener(e, handleVideo);
    handleVideo();

    return () => {
      video.srcObject = null;

      for (const e of events) video.removeEventListener(e, handleVideo);
    };
  }, [stream]);

  return (
    <div className="relative h-full w-full bg-black/20">
      <video
        ref={videoRef}
        autoPlay
        playsInline
        muted
        style={{ width: "100%", height: "100%", objectFit }}
      />
      <ConnectionOverlay state={connectionState} error={error} onRetry={retry} />
    </div>
  );
}
