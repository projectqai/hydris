import { toast } from "@hydris/ui/lib/sonner";
import { useThemeColors } from "@hydris/ui/lib/theme";
import { Package } from "lucide-react-native";
import { useEffect, useRef, useState } from "react";
import { Text, View } from "react-native";
import Animated, { FadeIn, FadeOut, ReduceMotion } from "react-native-reanimated";

import { Z } from "../aware/constants";
import { HISTORY_IMPORT_AVAILABLE } from "./history-features";
import { uploadMbtiles } from "./upload-mbtiles";
import { useMissionPack } from "./use-mission-pack";

const IS_WEB = process.env.EXPO_OS === "web";

const DROP_KINDS = [".zip", ".mcap", ".mbtiles"];

const DROP_HINT = ".zip mission pack to load, or .mbtiles map";

const DROP_HINT_WITH_HISTORY =
  ".zip mission pack to load, .mcap recordings to merge into history, or .mbtiles map";

function hasFiles(e: DragEvent): boolean {
  return e.dataTransfer?.types.includes("Files") ?? false;
}

function dropKind(file: File): string | undefined {
  const name = file.name.toLowerCase();

  return DROP_KINDS.find((ext) => name.endsWith(ext));
}

export function DropZone({
  onImported,
  onImportIntoHistory,
}: {
  onImported: () => void;
  onImportIntoHistory?: () => void;
}) {
  const [active, setActive] = useState(false);
  const counter = useRef(0);
  const t = useThemeColors();
  const { importPack, importIntoHistory } = useMissionPack();

  useEffect(() => {
    if (!IS_WEB) return;

    const onEnter = (e: DragEvent) => {
      if (!hasFiles(e)) return;
      e.preventDefault();
      counter.current += 1;

      if (counter.current === 1) setActive(true);
    };

    const onLeave = () => {
      counter.current = Math.max(0, counter.current - 1);

      if (counter.current === 0) setActive(false);
    };

    const onOver = (e: DragEvent) => {
      if (!hasFiles(e)) return;
      e.preventDefault();
    };

    const onDrop = (e: DragEvent) => {
      e.preventDefault();
      counter.current = 0;
      setActive(false);
      const files = [...(e.dataTransfer?.files ?? [])];
      const [file] = files;

      if (!file) return;

      // A pack import would load a dropped .mcap as a diagnostic dump and replace the history.
      if (new Set(files.flatMap((f) => dropKind(f) ?? [])).size > 1) {
        toast.error("Drop one kind of file at a time");

        return;
      }

      if (files.every((f) => f.name.toLowerCase().endsWith(".mcap"))) {
        if (!HISTORY_IMPORT_AVAILABLE || !onImportIntoHistory) {
          toast.error("This node cannot import recordings yet");

          return;
        }

        // Dropped recordings merge into the history. Loading one replaces the world and history,
        // so that lives in the command palette.
        onImportIntoHistory();
        void importIntoHistory(files.map((f) => ({ kind: "web", file: f })));

        return;
      }

      if (files.length > 1) {
        toast.error("Drop one mission pack or map at a time");

        return;
      }

      if (file.name.toLowerCase().endsWith(".mbtiles")) {
        void uploadMbtiles({ kind: "web", file });
      } else {
        void importPack({ kind: "web", file }).then((imported) => imported && onImported());
      }
    };

    window.addEventListener("dragenter", onEnter);
    window.addEventListener("dragleave", onLeave);
    window.addEventListener("dragover", onOver);
    window.addEventListener("drop", onDrop);

    return () => {
      window.removeEventListener("dragenter", onEnter);
      window.removeEventListener("dragleave", onLeave);
      window.removeEventListener("dragover", onOver);
      window.removeEventListener("drop", onDrop);
    };
  }, [importPack, importIntoHistory, onImported, onImportIntoHistory]);

  if (!active) return null;

  return (
    <View
      style={{
        position: "absolute",
        top: 0,
        left: 0,
        right: 0,
        bottom: 0,
        justifyContent: "center",
        alignItems: "center",
        zIndex: Z.DROP_ZONE,
      }}
      pointerEvents="none"
    >
      <Animated.View
        entering={FadeIn.duration(140).reduceMotion(ReduceMotion.System)}
        exiting={FadeOut.duration(120).reduceMotion(ReduceMotion.System)}
        style={{
          position: "absolute",
          top: 0,
          left: 0,
          right: 0,
          bottom: 0,
          backgroundColor: t.backdrop,
        }}
      />
      <Animated.View
        entering={FadeIn.duration(180).reduceMotion(ReduceMotion.System)}
        exiting={FadeOut.duration(120).reduceMotion(ReduceMotion.System)}
        style={{
          paddingHorizontal: 56,
          paddingVertical: 40,
          borderRadius: 10,
          backgroundColor: t.card,
          borderWidth: 1,
          borderColor: t.borderSubtle,
          borderTopColor: t.borderMedium,
          borderBottomColor: t.borderFaint,
          boxShadow: "0 24px 48px rgba(0, 0, 0, 0.7)",
          alignItems: "center",
        }}
      >
        <Package size={40} color={t.iconStrong} strokeWidth={1.5} aria-hidden />
        <Text className="font-sans-semibold mt-4 text-base" style={{ color: t.foreground }}>
          Drop file to load
        </Text>
        <Text className="mt-1.5 font-sans text-xs" style={{ color: t.mutedForeground }}>
          {HISTORY_IMPORT_AVAILABLE && onImportIntoHistory ? DROP_HINT_WITH_HISTORY : DROP_HINT}
        </Text>
      </Animated.View>
    </View>
  );
}
