import { View } from "react-native";
import { type MediaStream as NativeMediaStream, RTCView } from "react-native-webrtc";

import { ConnectionOverlay } from "./connection-overlay";
import type { StreamComponentProps } from "./types";

export function WebRTCStream({ media, objectFit = "cover" }: StreamComponentProps) {
  const { stream, connectionState, error, retry } = media;
  const streamURL = (stream as NativeMediaStream | null)?.toURL() ?? null;

  return (
    <View className="relative h-full w-full bg-black/20">
      {streamURL && (
        <RTCView
          streamURL={streamURL}
          objectFit={objectFit}
          style={{ width: "100%", height: "100%" }}
          // the view learns the video's size from its first frame, again for each new track
          onDimensionsChange={({ nativeEvent }) => {
            if (nativeEvent.width) media.frame();
          }}
        />
      )}
      <ConnectionOverlay state={connectionState} error={error} onRetry={retry} />
    </View>
  );
}
