"use no memo";

import { ControlButton } from "@hydris/ui/controls";
import { Field, FieldContent, FieldDescription, FieldTitle } from "@hydris/ui/field";
import { toast } from "@hydris/ui/lib/sonner";
import { ScrollShadow } from "@hydris/ui/scroll-shadow";
import { SwitchField } from "@hydris/ui/switch-field";
import { Tag } from "@hydris/ui/tag";
import { useCallback, useState } from "react";
import { ScrollView, Text, View } from "react-native";

import { errorMessage } from "../../../../../lib/api/error-message";
import { baseUrl } from "../../../../../lib/api/world-client";
import { formatBytes } from "../../../../../lib/format-bytes";
import { useStreamDownload } from "../../../../../lib/use-stream-download";
import { captureCurrentLayout } from "../../../../mission-pack/use-mission-pack";

export function MissionExportView({ onClose }: { onClose: () => void }) {
  const [includeMissionKit, setIncludeMissionKit] = useState(true);
  const [withArtifacts, setWithArtifacts] = useState(true);
  const [withPolicy, setWithPolicy] = useState(true);
  const { phase, bytes, start, cancel, stillShown } = useStreamDownload("mission-export");

  const handleExport = useCallback(async () => {
    const stamp = new Date().toISOString().replace(/[:.]/g, "-");

    try {
      const res = await start({
        url: `${baseUrl}/mission/export`,
        method: "POST",
        body: JSON.stringify({
          include_mission_kit: includeMissionKit,
          with_artifacts: withArtifacts,
          with_policy: withPolicy,
        }),
        prepare: includeMissionKit ? captureCurrentLayout : undefined,
        fallbackFilename: `hydris-mission-${stamp}.zip`,
        parentFolder: "Hydris-Missions",
        mimeType: "application/zip",
        description: "Mission pack",
        extension: ".zip",
      });

      if (!res) return;

      toast.info(res.kind === "browser" ? "Export started: mission pack" : `Saved as ${res.name}`);

      if (stillShown()) onClose();
    } catch (err) {
      console.error("[mission-pack] export failed", err);
      toast.error(errorMessage(err) || "Export failed");
    }
  }, [includeMissionKit, withArtifacts, withPolicy, onClose, start, stillShown]);

  return (
    <ScrollShadow size="sm" className="flex-1">
      <ScrollView className="flex-1" contentContainerClassName="px-4 py-2">
        <Text className="text-muted-foreground py-3 font-mono text-xs">
          Builds a mission pack (.zip) from this node's current world. Entities are always included.
          Choose what else goes in.
        </Text>

        <View>
          <Field orientation="horizontal" className="py-3">
            <FieldContent>
              <FieldTitle>World entities</FieldTitle>
              <FieldDescription>
                Devices, shapes, missions, and the rest of the world
              </FieldDescription>
            </FieldContent>
            <Tag>Always</Tag>
          </Field>

          <View className="bg-surface-overlay/6 h-px" />
          <SwitchField
            title="Layouts"
            description="Your saved dashboard layouts"
            value={includeMissionKit}
            onValueChange={setIncludeMissionKit}
          />

          <View className="bg-surface-overlay/6 h-px" />
          <SwitchField
            title="Media & files"
            description="Camera snapshots and other attached files"
            value={withArtifacts}
            onValueChange={setWithArtifacts}
          />

          <View className="bg-surface-overlay/6 h-px" />
          <SwitchField
            title="Access policy"
            description="Rules for who can connect and make changes"
            value={withPolicy}
            onValueChange={setWithPolicy}
          />
        </View>

        <ControlButton
          onPress={phase === "downloading" ? cancel : handleExport}
          label={
            phase === "downloading"
              ? `Cancel · ${formatBytes(bytes)}`
              : phase === "saving"
                ? "Saving to Downloads…"
                : "Export mission pack"
          }
          variant={phase === "idle" ? "success" : "default"}
          disabled={phase === "starting" || phase === "saving"}
          loading={phase === "starting" || phase === "saving"}
          size="lg"
          fullWidth
          labelClassName="font-mono text-xs font-semibold uppercase"
          className="mt-3"
        />
      </ScrollView>
    </ScrollShadow>
  );
}
