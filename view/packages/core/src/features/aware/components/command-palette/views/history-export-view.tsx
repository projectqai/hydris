import { PaletteFooter } from "@hydris/ui/command-palette/palette-footer";
import { ControlButton } from "@hydris/ui/controls";
import { ScrollShadow } from "@hydris/ui/scroll-shadow";
import { SwitchField } from "@hydris/ui/switch-field";
import { useEffect } from "react";
import { ScrollView, Text, View } from "react-native";

import { formatBytes } from "../../../../../lib/format-bytes";
import { HISTORY_FOXGLOVE_AVAILABLE } from "../../../../mission-pack/history-features";
import {
  clearEndedExport,
  exportHistory,
  type HistoryExportOptions,
  useHistoryExportStore,
} from "../../../store/history-export-store";
import { ErrorNotice } from "../../error-notice";

const PHASE = {
  downloading: "Downloading",
  saving: "Saving to Downloads",
  done: "Exported",
  cancelled: "Cancelled",
  error: "Export failed",
} as const;

const INTERNAL_DESCRIPTION =
  "Also those without routing, kept on this node. Off: only if nothing is routed. " +
  "All routing channels are exported.";

/** The size is unknown until the history is written, so progress shows bytes, not a share done. */
export function HistoryExportView({ onClose }: { onClose: () => void }) {
  const s = useHistoryExportStore();
  const busy = s.phase === "downloading" || s.phase === "saving";

  useEffect(clearEndedExport, []);

  const setOption = (o: Partial<HistoryExportOptions>) =>
    useHistoryExportStore.setState({ options: { ...s.options, ...o } });

  return (
    <View className="flex-1">
      <ScrollShadow size="sm" className="flex-1">
        <ScrollView className="flex-1" contentContainerClassName="px-4 py-2">
          <Text className="text-muted-foreground py-3 font-mono text-xs">
            The recorded history as one .mcap including raw data streams and logs
          </Text>

          <View>
            {HISTORY_FOXGLOVE_AVAILABLE && (
              <>
                <SwitchField
                  title="For Foxglove"
                  description="Video, images and audio in Foxglove's schemas. slightly lossy."
                  value={s.options.foxglove}
                  onValueChange={(foxglove) => setOption({ foxglove })}
                  readOnly={busy}
                />

                <View className="bg-surface-overlay/6 h-px" />
              </>
            )}
            <SwitchField
              title="Internal entities"
              description={INTERNAL_DESCRIPTION}
              value={s.options.internal}
              onValueChange={(internal) => setOption({ internal })}
              readOnly={busy}
            />
          </View>

          {s.phase !== "idle" && (
            <View className="gap-3 py-3">
              <View className="flex-row justify-between">
                <Text className="text-foreground font-sans-medium text-sm">{PHASE[s.phase]}</Text>
                {s.phase !== "cancelled" && (
                  <Text
                    className="text-muted-foreground font-mono text-xs"
                    testID="history-export-bytes"
                  >
                    {formatBytes(s.bytes)}
                  </Text>
                )}
              </View>
              {s.phase === "done" && (
                <Text className="text-foreground font-mono text-xs" numberOfLines={2}>
                  Saved as {s.savedAs}
                </Text>
              )}
              {s.phase === "error" && s.error !== undefined && <ErrorNotice>{s.error}</ErrorNotice>}
            </View>
          )}
        </ScrollView>
      </ScrollShadow>
      <PaletteFooter>
        <ControlButton
          onPress={
            s.phase === "downloading"
              ? () => s.cancel?.()
              : s.phase === "idle" || s.phase === "cancelled" || s.phase === "error"
                ? () => void exportHistory()
                : onClose
          }
          label={
            s.phase === "downloading"
              ? "Cancel"
              : s.phase === "saving"
                ? "Hide"
                : s.phase === "done"
                  ? "Done"
                  : s.phase === "error"
                    ? "Try again"
                    : "Export"
          }
          variant={
            s.phase === "done" || s.phase === "idle" || s.phase === "cancelled"
              ? "success"
              : "default"
          }
          size="lg"
          fullWidth
          labelClassName="font-mono text-xs font-semibold uppercase"
        />
      </PaletteFooter>
    </View>
  );
}
