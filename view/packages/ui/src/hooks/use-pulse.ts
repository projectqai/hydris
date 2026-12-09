import { useEffect } from "react";
import {
  cancelAnimation,
  useAnimatedStyle,
  useReducedMotion,
  useSharedValue,
  withRepeat,
  withTiming,
} from "react-native-reanimated";

export function usePulse(active: boolean) {
  const opacity = useSharedValue(1);
  const reduced = useReducedMotion();

  useEffect(() => {
    if (active && !reduced) {
      opacity.set(withRepeat(withTiming(0.3, { duration: 800 }), -1, true));

      return;
    }

    cancelAnimation(opacity);
    opacity.set(withTiming(1, { duration: 100 }));
  }, [active, reduced, opacity]);

  return useAnimatedStyle(() => ({ opacity: opacity.get() }));
}
