import { cssInterop } from "nativewind";
import type { ComponentPropsWithRef } from "react";
import { KeyboardAwareScrollView } from "react-native-keyboard-controller";

cssInterop(KeyboardAwareScrollView, {
  className: "style",
  contentContainerClassName: "contentContainerStyle",
});

// the keyboard toolbar's fixed height, which the library does not export
const KEYBOARD_TOOLBAR_HEIGHT = 42;
const KEYBOARD_GAP = 16;

// React Native lacks the browser's scrolling of a focused field clear of the keyboard
export function ScrollArea(props: ComponentPropsWithRef<typeof KeyboardAwareScrollView>) {
  return (
    <KeyboardAwareScrollView bottomOffset={KEYBOARD_TOOLBAR_HEIGHT + KEYBOARD_GAP} {...props} />
  );
}
