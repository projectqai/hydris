import { ControlButton, ControlInput } from "@hydris/ui/controls";
import { toast } from "@hydris/ui/lib/sonner";
import { ScrollArea } from "@hydris/ui/scroll-area";
import { ScrollShadow } from "@hydris/ui/scroll-shadow";
import { useCallback, useState } from "react";
import { Text, View } from "react-native";

import { errorMessage } from "../../../../../lib/api/error-message";
import { baseUrl } from "../../../../../lib/api/world-client";
import { formatBytes } from "../../../../../lib/format-bytes";
import { useStreamDownload } from "../../../../../lib/use-stream-download";

function FieldRow({ label, description }: { label: string; description?: string }) {
  return (
    <View className="gap-0.5 py-2">
      <Text className="text-foreground font-sans-medium text-sm">{label}</Text>
      {description && (
        <Text className="text-muted-foreground font-mono text-xs">{description}</Text>
      )}
    </View>
  );
}

export function DiagnosticExportView({ onClose }: { onClose: () => void }) {
  const [note, setNote] = useState("");
  const { phase, bytes, start, cancel, stillShown } = useStreamDownload("diagnostic-export");

  const handleExport = useCallback(async () => {
    const stamp = new Date().toISOString().replace(/[:.]/g, "-");

    try {
      const res = await start({
        url: `${baseUrl}/diagnostic/export`,
        method: "POST",
        body: JSON.stringify({ user_note: note || undefined }),
        fallbackFilename: `hydris-diagnostic-${stamp}.mcap`,
        parentFolder: "Hydris-Diagnostics",
        mimeType: "application/x-mcap",
        description: "Diagnostic dump",
        extension: ".mcap",
      });

      if (!res) return;

      toast.info(
        res.kind === "browser" ? "Export started: diagnostic dump" : `Saved as ${res.name}`,
      );

      if (stillShown()) onClose();
    } catch (err) {
      toast.error(errorMessage(err) || "Export failed");
    }
  }, [note, onClose, start, stillShown]);

  return (
    <ScrollShadow size="sm" className="flex-1">
      <ScrollArea
        className="flex-1"
        contentContainerClassName="px-4 py-2"
        keyboardShouldPersistTaps="handled"
      >
        <Text className="text-muted-foreground py-3 font-mono text-xs">
          This will download a diagnostic dump (one .mcap file) containing the following data from
          this node.
        </Text>
        <View>
          <FieldRow label="World state" description="All entities in the current world" />
          <View className="bg-surface-overlay/6 h-px" />
          <FieldRow label="Engine logs" description="Recent log output from this session" />
          <View className="bg-surface-overlay/6 h-px" />
          <FieldRow label="System info" description="Hostname, OS, version, uptime" />
          <View className="bg-surface-overlay/6 h-px" />
          <FieldRow label="Recorded history" description="Every recorded change, for scrubbing" />
          <View className="bg-surface-overlay/6 h-px" />
          <FieldRow label="Artifacts" description="Files referenced by entities" />
        </View>

        <View className="mt-5 gap-1.5">
          <View className="gap-0.5">
            <Text className="text-foreground font-sans-medium text-sm">Description</Text>
            <Text className="text-muted-foreground font-mono text-xs">
              What happened? (optional)
            </Text>
          </View>
          <ControlInput
            value={note}
            onChangeText={setNote}
            placeholder="e.g. map tiles not loading after restart"
            multiline
            textAlignVertical="top"
            className="h-32 p-3 text-xs"
          />
        </View>

        <ControlButton
          onPress={phase === "downloading" ? cancel : handleExport}
          label={
            phase === "downloading"
              ? `Cancel · ${formatBytes(bytes)}`
              : phase === "saving"
                ? "Saving to Downloads…"
                : "Export diagnostic"
          }
          variant={phase === "idle" ? "success" : "default"}
          disabled={phase === "starting" || phase === "saving"}
          loading={phase === "starting" || phase === "saving"}
          size="lg"
          fullWidth
          labelClassName="font-mono text-xs font-semibold uppercase"
          className="mt-3"
        />
      </ScrollArea>
    </ScrollShadow>
  );
}
