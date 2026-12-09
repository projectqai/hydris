import { Text, View } from "react-native";

import { cn } from "../lib/utils";

// React Native has no element-type selector, so a pressable around the chip carries these classes
// to give the chip its hover and press look and to round its focus outline
export const OVERLAY_CHIP_PRESSABLE = "group/overlay-chip rounded";

type OverlayChipVariant = "default" | "destructive";

const OVERLAY_CHIP_TEXT: Record<OverlayChipVariant, string> = {
  default: "text-foreground/75",
  destructive: "text-red-foreground italic",
};

// the opaque base keeps the text contrast the same over any video frame
export function OverlayChip({
  children,
  variant = "default",
  className,
}: {
  children: string;
  variant?: OverlayChipVariant;
  className?: string;
}) {
  return (
    <View className={cn("bg-background rounded", className)}>
      <View
        className={cn(
          "border-foreground/20 rounded border px-2 py-1",
          "group-hover/overlay-chip:bg-glass-hover group-active/overlay-chip:bg-glass-active",
        )}
      >
        <Text className={cn("font-mono text-xs", OVERLAY_CHIP_TEXT[variant])}>{children}</Text>
      </View>
    </View>
  );
}
