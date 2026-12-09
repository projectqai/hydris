import type { RefObject } from "react";
import { useLayoutEffect } from "react";
import type { TextInput } from "react-native";
import { KeyboardController } from "react-native-keyboard-controller";

// React Native blurs a focused input as it unmounts, but on Android the blur reaches a view that is
// already gone, so the keyboard stays open. Runs before the input's own cleanup detaches the ref.
export function useDismissKeyboardOnUnmount(inputRef: RefObject<TextInput | null>) {
  useLayoutEffect(
    () => () => {
      if (inputRef.current?.isFocused()) void KeyboardController.dismiss();
    },
    [inputRef],
  );
}
