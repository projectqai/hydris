import { Minus, Plus } from "lucide-react-native";
import { useCallback, useRef, useState } from "react";
import type { TextInput } from "react-native";
import { Text, View } from "react-native";

import { ControlIconButton } from "./control-button";
import { ControlInput } from "./control-input";

export type ControlStepperProps = {
  value: number;
  onValueChange: (value: number) => void;
  min?: number;
  max?: number;
  step: number;
  unit?: string;
  readOnly?: boolean;
  accessibilityLabel: string;
};

function clamp(value: number, min?: number, max?: number): number {
  if (min != null && value < min) return min;
  if (max != null && value > max) return max;
  return value;
}

export function ControlStepper({
  value,
  onValueChange,
  min,
  max,
  step,
  unit,
  readOnly,
  accessibilityLabel,
}: ControlStepperProps) {
  const inputRef = useRef<TextInput>(null);
  const [text, setText] = useState<string | null>(null);
  const atMin = min != null && value <= min;
  const atMax = max != null && value >= max;

  const decrement = useCallback(() => {
    setText(null);
    onValueChange(clamp(value - step, min, max));
  }, [value, step, min, max, onValueChange]);

  const increment = useCallback(() => {
    setText(null);
    onValueChange(clamp(value + step, min, max));
  }, [value, step, min, max, onValueChange]);

  // typing 25 with min 10 passes through 2, so out of range text waits for blur to clamp
  const handleTextChange = useCallback(
    (next: string) => {
      setText(next);
      const num = Number(next);

      if (next.trim() !== "" && num === clamp(num, min, max)) {
        onValueChange(num);
      }
    },
    [min, max, onValueChange],
  );

  const handleBlur = useCallback(() => {
    const num = Number(text);
    setText(null);

    if (text?.trim() && !Number.isNaN(num) && num !== clamp(num, min, max)) {
      onValueChange(clamp(num, min, max));
    }
  }, [text, min, max, onValueChange]);

  return (
    <View className="flex-row items-center gap-1.5">
      <ControlIconButton
        icon={Minus}
        iconSize={14}
        iconStrokeWidth={2}
        onPress={decrement}
        size="sm"
        disabled={readOnly || atMin}
        accessibilityLabel={`Decrease ${accessibilityLabel}`}
      />
      <ControlInput
        ref={inputRef}
        value={text ?? String(value)}
        onChangeText={handleTextChange}
        onBlur={handleBlur}
        keyboardType="numeric"
        editable={!readOnly}
        accessibilityLabel={accessibilityLabel}
        className="w-16 text-center tabular-nums"
      />
      {unit ? <Text className="text-on-surface/65 font-mono text-xs">{unit}</Text> : null}
      <ControlIconButton
        icon={Plus}
        iconSize={14}
        iconStrokeWidth={2}
        onPress={increment}
        size="sm"
        disabled={readOnly || atMax}
        accessibilityLabel={`Increase ${accessibilityLabel}`}
      />
    </View>
  );
}
