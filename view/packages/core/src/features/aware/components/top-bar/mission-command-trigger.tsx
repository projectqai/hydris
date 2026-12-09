import { useThemeColors } from "@hydris/ui/lib/theme";
import { fmtAgo, fmtClock, nextAgoChange } from "@hydris/ui/lib/time-format";
import { CommandTrigger } from "@hydris/ui/top-bar/command-trigger";
import { memo, useContext } from "react";

import { useNowSinceMs } from "../../../../lib/use-now-since";
import { useMissionState } from "../../../mission/use-mission-state";
import { PaletteContext } from "../../palette-context";
import { useEntityStore } from "../../store/entity-store";
import { useHistoryStore } from "../../store/history-store";

export const MissionCommandTrigger = memo(function MissionCommandTrigger() {
  const historyAt = useEntityStore((st) => st.historyAt);

  if (historyAt !== null) return <BackToLive at={historyAt} />;

  return <MissionTrigger />;
});

function MissionTrigger() {
  const palette = useContext(PaletteContext);
  const status = useMissionState();
  return <CommandTrigger onPress={() => palette.open()} status={status} />;
}

function BackToLive({ at }: { at: number }) {
  const t = useThemeColors();
  const goLive = useHistoryStore((st) => st.goLive);
  const now = useNowSinceMs(at, nextAgoChange);
  const ago = fmtAgo(now - at);

  return (
    <CommandTrigger
      onPress={goLive}
      label="Back to live"
      status={{ severity: "pending", label: ago }}
      frame={t.pendingForeground}
      accessibilityLabel={`Back to live ${ago}, history at ${fmtClock(at, now)}`}
    />
  );
}
