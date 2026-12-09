import { ToggleSwitch } from "./controls/toggle-switch";
import { Field, FieldContent, FieldDescription, FieldLabel, FieldTitle } from "./field";
import { cn } from "./lib/utils";

export function SwitchField({
  title,
  description,
  value,
  onValueChange,
  readOnly,
  className,
}: {
  title: string;
  description: string;
  value: boolean;
  onValueChange: (value: boolean) => void;
  readOnly?: boolean;
  className?: string;
}) {
  return (
    <FieldLabel className={cn("py-3", className)}>
      <Field orientation="horizontal">
        <FieldContent>
          <FieldTitle>{title}</FieldTitle>
          <FieldDescription>{description}</FieldDescription>
        </FieldContent>
        <ToggleSwitch
          value={value}
          onValueChange={onValueChange}
          accessibilityLabel={title}
          readOnly={readOnly}
        />
      </Field>
    </FieldLabel>
  );
}
