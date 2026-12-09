import type { ReactNode, RefObject } from "react";
import type { TextInput } from "react-native";

export function FieldToolbarRoot({ children }: { children: ReactNode }) {
  return children;
}

// eslint-disable-next-line @typescript-eslint/no-unused-vars
export function useFieldToolbar(input: RefObject<TextInput | null>, inGroup: boolean) {}
