import { useThemeColors } from "@hydris/ui/lib/theme";
import { View } from "react-native";
import { WebView } from "react-native-webview";

import { ConnectionOverlay } from "../video-stream/connection-overlay";
import { toEmbedUrl } from "./embed-providers";
import { useEmbedStatus } from "./use-embed-status";

export function EmbedPane({ url }: { url: string }) {
  const t = useThemeColors();
  const { state, error, reloadKey, loaded, failed, retry } = useEmbedStatus(url);

  return (
    <View className="flex-1" style={{ backgroundColor: t.background }}>
      <WebView
        key={reloadKey}
        // video sites refuse embeds without a referrer
        source={{ uri: toEmbedUrl(url), headers: { Referer: "https://hydris.app" } }}
        allowsInlineMediaPlayback
        mediaPlaybackRequiresUserAction={false}
        javaScriptEnabled
        domStorageEnabled
        allowsFullscreenVideo
        onLoad={loaded}
        onError={(e) => failed(e.nativeEvent.description || "Failed to load content")}
        style={{ flex: 1, backgroundColor: "transparent" }}
      />
      <ConnectionOverlay state={state} error={error} onRetry={retry} />
    </View>
  );
}
