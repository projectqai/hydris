import { createContext, useCallback, useRef } from "react";
import type { View } from "react-native";

export type RovingItem = { index: number; disabled: boolean; node: View };

export const ItemIndexContext = createContext(0);

function enabledInOrder(items: Map<string, RovingItem>) {
  return [...items.entries()]
    .filter(([, item]) => !item.disabled)
    .sort(([, a], [, b]) => a.index - b.index);
}

export function useRovingFocus() {
  const items = useRef(new Map<string, RovingItem>());

  const registerItem = useCallback((value: string, item: RovingItem) => {
    items.current.set(value, item);

    return () => {
      if (items.current.get(value) === item) items.current.delete(value);
    };
  }, []);

  const focusItem = useCallback((value: string) => items.current.get(value)?.node.focus(), []);

  const focusFirst = useCallback(() => enabledInOrder(items.current)[0]?.[1].node.focus(), []);

  const moveFocus = useCallback((from: string, step: number, wrap: boolean) => {
    const order = enabledInOrder(items.current);
    const at = order.findIndex(([value]) => value === from);
    const [next, item] = (wrap ? order.at((at + step) % order.length) : order[at + step]) ?? [];

    item?.node.focus();

    return next;
  }, []);

  return { registerItem, focusItem, focusFirst, moveFocus };
}
