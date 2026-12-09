import type { PropsWithChildren, ReactNode } from "react";
import { Text, View } from "react-native";

import { METRIC_TOKENS } from "./lib/metric-tokens";
import { cn } from "./lib/utils";

type TilePartProps = PropsWithChildren<{ className?: string }>;

export type TileHeaderSizes = { name: number; text: number; icon: number; gap: number };

export type TileHeaderContent = {
  name: string | undefined;
  timestamp?: string;
  meta?: (sizes: TileHeaderSizes) => ReactNode;
};

const DEFAULT_HEADER_SIZES: TileHeaderSizes = {
  name: METRIC_TOKENS.headerText,
  text: METRIC_TOKENS.headerText,
  icon: Math.round(METRIC_TOKENS.headerText * 1.3),
  gap: 8,
};

export function Tile({ className, children }: TilePartProps) {
  return (
    <View className={cn("border-background bg-background flex-1 border", className)}>
      <View className="flex-1 overflow-hidden" style={{ padding: METRIC_TOKENS.padding }}>
        {children}
      </View>
    </View>
  );
}

export function TileHeader({
  content,
  sizes = DEFAULT_HEADER_SIZES,
  className,
}: {
  content: TileHeaderContent;
  sizes?: TileHeaderSizes;
  className?: string;
}) {
  return (
    <View
      className={cn("flex-row items-center justify-between", className)}
      style={{ marginBottom: sizes.gap }}
    >
      <Text
        className="font-sans-semibold text-foreground/80 min-w-0 shrink"
        style={{ fontSize: sizes.name }}
        numberOfLines={1}
      >
        {content.name}
      </Text>
      <View className="ml-3 shrink-0 flex-row items-center" style={{ gap: 8 }}>
        {content.timestamp ? (
          <Text
            className="font-sans-semibold text-foreground/70 tabular-nums"
            style={{ fontSize: sizes.text }}
          >
            {content.timestamp}
          </Text>
        ) : null}
        {content.meta?.(sizes)}
      </View>
    </View>
  );
}

// min-h-0 lets the content shrink so a footer below it stays inside the tile
export function TileContent({ className, children }: TilePartProps) {
  return <View className={cn("min-h-0 flex-1", className)}>{children}</View>;
}

export function TileFooter({ className, children }: TilePartProps) {
  return <View className={cn("mt-2 flex-row items-center", className)}>{children}</View>;
}
