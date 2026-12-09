// How late after capture a camera's frames are shown here: the whole way, from the camera to this
// screen. The server sends each frame's capture time with it (RTP abs-capture-time); the browser
// reports it for the newest packet of a source (RTCRtpReceiver.getSynchronizationSources), and,
// for each frame it shows, its RTP timestamp and when it will be on the screen
// (requestVideoFrameCallback). Sender and viewer clocks are taken to agree: on one machine they
// do, between machines as far as their clocks are synchronised.

// NTP time (abs-capture-time) starts in 1900, unix time in 1970
const NTP_UNIX_OFFSET_MS = 2208988800000;
// the RTP clock of video, ticks per ms
const RTP_VIDEO_KHZ = 90;

export type CaptureSource = { rtpTimestamp: number; captureTimestamp: number };

/** when the frame of RTP timestamp `rtp` was captured, unix ms, from a source's newest packet:
 * its RTP timestamp and capture time (NTP ms). The RTP clock may have wrapped between them. */
export function captureTimeOf(rtp: number, source: CaptureSource): number {
  // the difference as a signed 32-bit number: wraps of the 32-bit timestamp cancel out
  const ticks = (rtp - source.rtpTimestamp) | 0;
  return source.captureTimestamp - NTP_UNIX_OFFSET_MS + ticks / RTP_VIDEO_KHZ;
}

/** the source of a receiver that says when its frames were captured, if any */
export function captureSourceOf(receiver: RTCRtpReceiver): CaptureSource | null {
  for (const s of receiver.getSynchronizationSources()) {
    // not in every browser's types yet
    const capture = (s as { captureTimestamp?: number }).captureTimestamp;
    if (capture) return { rtpTimestamp: s.rtpTimestamp, captureTimestamp: capture };
  }
  return null;
}

/** the median of values, which is not empty */
export function median(values: readonly number[]): number {
  const v = [...values].sort((a, b) => a - b);
  const mid = v.length >> 1;
  return v.length % 2 ? v[mid]! : (v[mid - 1]! + v[mid]!) / 2;
}
