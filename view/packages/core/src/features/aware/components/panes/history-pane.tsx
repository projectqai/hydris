import { ClipView } from "@hydris/clip-view";
import { useKeyboardShortcut } from "@hydris/ui/keyboard";
import type { TimeWindow } from "@hydris/ui/lib/time-window";
import { useEffect, useState } from "react";
import type { LayoutChangeEvent } from "react-native";
import { StyleSheet, View } from "react-native";
import { useSharedValue } from "react-native-reanimated";

import { useScreenEdgeInsets } from "../../../../lib/use-screen-edge-insets";
import { useHistoryStore } from "../../store/history-store";
import { HistoryControls } from "./history-controls";
import { HistoryMinimal, MINIMAL_MAX_PX } from "./history-minimal";
import { HistoryOverview } from "./history-overview";
import { HistoryTrack } from "./history-track";

function togglePlay() {
  if (document.querySelector('[aria-modal="true"]')) return false;

  useHistoryStore.getState().togglePlay();

  return true;
}

export function HistoryPane() {
  const show = useHistoryStore((s) => s.show);
  const [height, setHeight] = useState(0);
  const edges = useScreenEdgeInsets();
  const preview = useSharedValue<TimeWindow | null>(null);

  useEffect(() => show("timeline"), [show]);

  useKeyboardShortcut(" ", togglePlay, { yieldToFocus: true });

  const onLayout = (event: LayoutChangeEvent) => {
    setHeight(event.nativeEvent.layout.height);
    edges.onLayout();
  };

  const minimal = height > 0 && height < MINIMAL_MAX_PX;

  return (
    <ClipView style={styles.fill}>
      <View
        ref={edges.ref}
        className="flex-1 select-none"
        testID="scrubber-pane"
        onLayout={onLayout}
      >
        {minimal ? (
          <HistoryMinimal insets={edges.insets} />
        ) : (
          <>
            <HistoryOverview insets={edges.insets} preview={preview} />
            <HistoryTrack preview={preview} />
            <HistoryControls insets={edges.insets} />
          </>
        )}
      </View>
    </ClipView>
  );
}

const styles = StyleSheet.create({ fill: { flex: 1 } });
