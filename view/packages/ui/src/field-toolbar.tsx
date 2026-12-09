import type { ReactNode, RefObject } from "react";
import type { TextInput } from "react-native";

// The keyboard's own key cannot leave a multi-line input, so while an input of a field group is
// focused the root shows previous, next and done buttons above the keyboard. Wraps the app once.

// eslint-disable-next-line @typescript-eslint/no-unused-vars
export function FieldToolbarRoot(props: { children: ReactNode }): ReactNode {
  throw new Error("Platform-specific implementation not loaded");
}

export function useFieldToolbar(
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  input: RefObject<TextInput | null>,
  // eslint-disable-next-line @typescript-eslint/no-unused-vars
  inGroup: boolean,
): void {
  throw new Error("Platform-specific implementation not loaded");
}
