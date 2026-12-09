import { cn } from "@hydris/ui/lib/utils";
import { Text, View } from "react-native";

import { LIGHT_LAYERS } from "../../map-search";
import { useMapEngineStore } from "../../store/map-engine-store";
import { selectIsPlacing, useMapModeStore } from "../../store/map-mode-store";
import { useMapStore } from "../../store/map-store";
import { resolveMapStepLine } from "./resolve-map-step-line";

export function MapStepLine() {
  const isTouchInput = useMapEngineStore((state) => state.pointerType === "touch");

  const line = useMapModeStore((state) =>
    resolveMapStepLine({ isPlacing: selectIsPlacing(state), mode: state.mode }, isTouchInput),
  );
  const baseLayer = useMapStore((state) => state.layer);

  if (!line) return null;

  const isLight = LIGHT_LAYERS.has(baseLayer);
  return (
    <View
      pointerEvents="none"
      className={cn(
        "absolute top-3 left-3 z-10 max-w-[65%] rounded-md px-3 py-2",
        isLight ? "bg-white/80" : "bg-black/80",
      )}
    >
      <Text
        selectable={false}
        className={cn("font-sans-medium text-12", isLight ? "text-black" : "text-white")}
      >
        {line}
      </Text>
    </View>
  );
}
