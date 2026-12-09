import type { ComponentProps } from "react";
import { View } from "react-native";

import { cn } from "../lib/utils";

export function PaletteFooter({ className, ...props }: ComponentProps<typeof View>) {
  return <View className={cn("border-foreground/8 border-t px-4 py-3", className)} {...props} />;
}
