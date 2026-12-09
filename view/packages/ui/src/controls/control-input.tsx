import { forwardRef, type ReactNode, useCallback, useRef, useState } from "react";
import type { TextInputProps } from "react-native";
import { Dimensions, Platform, TextInput, View } from "react-native";
import { KeyboardController } from "react-native-keyboard-controller";

import { useFieldControl, useFieldGroupFocus } from "../field";
import { useFieldToolbar } from "../field-toolbar";
import { useDismissKeyboardOnUnmount } from "../hooks/use-dismiss-keyboard-on-unmount";
import { useThemeColors } from "../lib/theme";
import { cn } from "../lib/utils";

const PHONE_SHORT_SIDE = 600;

export type ControlInputProps = TextInputProps & {
  className?: string;
  suffix?: ReactNode;
};

export const ControlInput = forwardRef<TextInput, ControlInputProps>(function ControlInput(
  { className, style, onFocus, onBlur, suffix, ...props },
  ref,
) {
  const t = useThemeColors();
  const [focused, setFocused] = useState(false);
  const inputRef = useRef<TextInput>(null);
  const editable = props.editable !== false && !props.readOnly;
  const group = useFieldGroupFocus();

  useFieldControl({ activate: () => inputRef.current?.focus(), editable });
  useDismissKeyboardOnUnmount(inputRef);
  useFieldToolbar(inputRef, group !== null);

  const enterUnclaimed = !props.multiline && !props.onSubmitEditing;
  const screen = Dimensions.get("screen");
  // a phone's landscape keyboard covers the form, so the next field would be edited without its title
  const onPhone = Math.min(screen.width, screen.height) < PHONE_SHORT_SIDE;
  const enterFocusesNext = group !== null && Platform.OS !== "web" && enterUnclaimed && !onPhone;

  // the keyboard keeps the return key it opened with, and an input learns its place in the group
  // only after focus, so the last input also says next and closes the keyboard instead
  const submitInGroup = () => {
    if (group !== null && group.index === group.count - 1) {
      inputRef.current?.blur();

      return;
    }

    KeyboardController.setFocusTo("next");
  };

  const setRefs = useCallback(
    (node: TextInput | null) => {
      inputRef.current = node;

      if (typeof ref === "function") ref(node);
      else if (ref) ref.current = node;
    },
    [ref],
  );

  const input = (
    <TextInput
      ref={setRefs}
      placeholderTextColor={t.placeholder}
      autoCorrect={false}
      autoCapitalize="none"
      spellCheck={false}
      {...props}
      {...(enterFocusesNext && {
        returnKeyType: "next",
        submitBehavior: "submit",
        onSubmitEditing: submitInGroup,
      })}
      onFocus={(e) => {
        setFocused(true);
        onFocus?.(e);
      }}
      onBlur={(e) => {
        setFocused(false);
        onBlur?.(e);
      }}
      className={cn("text-foreground px-3 py-2 font-mono text-sm", suffix && "flex-1", className)}
      style={[
        { backgroundColor: "transparent" },
        // @ts-expect-error outlineStyle is a React Native Web prop
        Platform.OS === "web" && { outlineStyle: "none" },
        style,
      ]}
    />
  );

  return (
    <View
      className={cn(
        "bg-control-input overflow-hidden rounded-lg border",
        focused ? "border-control-border-hover" : "border-control-border",
      )}
    >
      {suffix ? (
        <View className="flex-row items-center">
          {input}
          {suffix}
        </View>
      ) : (
        input
      )}
    </View>
  );
});
