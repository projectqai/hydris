import { createContext, type ReactNode, type RefObject, use, useCallback, useEffect } from "react";
import { findNodeHandle, StyleSheet, type TextInput } from "react-native";
import { KeyboardToolbar, useKeyboardHandler } from "react-native-keyboard-controller";
import Animated, { useAnimatedStyle, useSharedValue } from "react-native-reanimated";

type RegisterInput = (tag: number) => () => void;

const FieldToolbarContext = createContext<RegisterInput | null>(null);

export function FieldToolbarRoot({ children }: { children: ReactNode }) {
  const tags = useSharedValue<number[]>([]);
  const shown = useSharedValue(false);

  // decided on the UI thread as the keyboard starts, because a render after focus lands once the
  // keyboard is already open. Closing keeps the toolbar, which slides off with the keyboard.
  useKeyboardHandler(
    {
      onStart: (e) => {
        "worklet";

        if (e.height > 0) shown.set(tags.get().includes(e.target));
      },
    },
    [],
  );

  const visibility = useAnimatedStyle(() => ({ display: shown.get() ? "flex" : "none" }));

  const register = useCallback<RegisterInput>(
    (tag) => {
      tags.modify((current) => {
        "worklet";

        return [...current, tag];
      });

      return () =>
        tags.modify((current) => {
          "worklet";

          return current.filter((t) => t !== tag);
        });
    },
    [tags],
  );

  return (
    <FieldToolbarContext value={register}>
      {children}
      {/* the toolbar sets its arrow states only from focus events, so it stays mounted for the first one */}
      <Animated.View pointerEvents="box-none" style={[StyleSheet.absoluteFill, visibility]}>
        <KeyboardToolbar />
      </Animated.View>
    </FieldToolbarContext>
  );
}

export function useFieldToolbar(input: RefObject<TextInput | null>, inGroup: boolean) {
  const register = use(FieldToolbarContext);

  useEffect(() => {
    if (!inGroup || !register) return;

    const tag = findNodeHandle(input.current);

    if (tag === null) return;

    return register(tag);
  }, [input, inGroup, register]);
}
