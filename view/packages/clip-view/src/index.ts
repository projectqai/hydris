import { requireNativeView } from "expo";
import type { ComponentType } from "react";
import { View, type ViewProps } from "react-native";

/**
 * A View that clips its children, so an animation inside repaints only its own area on Android
 * instead of the whole window. Elsewhere a plain View.
 */
export const ClipView: ComponentType<ViewProps> =
  process.env.EXPO_OS === "android" ? requireNativeView("ClipView") : View;
