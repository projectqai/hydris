import { useThemeColors } from "@hydris/ui/lib/theme";
import { View } from "react-native";

import { baseUrl } from "../../../../lib/api/world-client";
import { ConnectionOverlay } from "../video-stream/connection-overlay";
import { canEmbedFullscreen, toEmbedUrl } from "./embed-providers";
import { useEmbedStatus } from "./use-embed-status";

export function EmbedPane({ url }: { url: string }) {
  const t = useThemeColors();
  const { state, error, loaded } = useEmbedStatus(url);

  // a frame whose page cannot load still fires load in the browser, so web knows only
  // whether it is loading
  return (
    <View className="flex-1" style={{ backgroundColor: t.background }}>
      <iframe
        src={toEmbedUrl(url, window.location.hostname)}
        onLoad={loaded}
        style={{ width: "100%", height: "100%", border: "none" }}
        allow="accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture"
        allowFullScreen={canEmbedFullscreen(url, baseUrl)}
        title="Embedded content"
      />
      <ConnectionOverlay state={state} error={error} />
    </View>
  );
}
