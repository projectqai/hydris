export const RTCPeerConnection =
  typeof window !== "undefined" ? window.RTCPeerConnection : (undefined as never);
export const RTCSessionDescription =
  typeof window !== "undefined" ? window.RTCSessionDescription : (undefined as never);
