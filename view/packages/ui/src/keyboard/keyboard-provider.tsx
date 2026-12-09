import { type ReactNode, useEffect, useMemo, useRef } from "react";
import { BackHandler } from "react-native";

import {
  type KeyBlock,
  KeyboardContext,
  type KeyPress,
  type ShortcutRegistration,
} from "./keyboard-context";

type KeyboardProviderProps = {
  children: ReactNode;
};

type WebKeyboardEvent = KeyPress & {
  preventDefault: () => void;
  stopPropagation: () => void;
};

const NON_TEXT_INPUTS = new Set([
  "button",
  "checkbox",
  "color",
  "file",
  "image",
  "radio",
  "range",
  "reset",
  "submit",
]);

const CONTROL_ROLES = new Set([
  "button",
  "checkbox",
  "link",
  "menuitem",
  "option",
  "radio",
  "switch",
  "tab",
]);

const CONTROL_KEYS = new Set(["Enter", " ", "ArrowUp", "ArrowDown", "ArrowLeft", "ArrowRight"]);
const SLIDER_KEYS = new Set([...CONTROL_KEYS, "Home", "End", "PageUp", "PageDown"]);

function focusedControlKeeps(target: EventTarget | null, key: string): boolean {
  if (key === "Escape" || key === "Tab" || !(target instanceof HTMLElement)) return false;

  if (
    (target instanceof HTMLInputElement && !NON_TEXT_INPUTS.has(target.type)) ||
    target instanceof HTMLTextAreaElement ||
    target instanceof HTMLSelectElement ||
    target.isContentEditable
  )
    return true;

  const role =
    target.getAttribute("role") ?? (target instanceof HTMLButtonElement ? "button" : null);

  // rows driven by a list highlight sit outside the tab order and leave their keys to the list.
  // a radio in a roving group is outside it too, but it holds real focus and keeps its keys.
  if (role === null || (target.tabIndex < 0 && role !== "radio")) return false;

  if (role === "slider") return SLIDER_KEYS.has(key);

  return CONTROL_ROLES.has(role) && CONTROL_KEYS.has(key);
}

declare const window:
  | {
      addEventListener: (
        event: string,
        handler: (e: WebKeyboardEvent) => void,
        capture?: boolean,
      ) => void;
      removeEventListener: (
        event: string,
        handler: (e: WebKeyboardEvent) => void,
        capture?: boolean,
      ) => void;
    }
  | undefined;

export function KeyboardProvider({ children }: KeyboardProviderProps) {
  const registryRef = useRef<Map<string, ShortcutRegistration>>(new Map());
  const layersRef = useRef<string[]>([]);
  const blocksRef = useRef<Set<KeyBlock>>(new Set());

  const value = useMemo(
    () => ({
      register: (shortcut: ShortcutRegistration) => {
        registryRef.current.set(shortcut.id, shortcut);

        return () => {
          registryRef.current.delete(shortcut.id);
        };
      },
      addLayer: (layer: string) => {
        layersRef.current.push(layer);

        return () => {
          layersRef.current = layersRef.current.filter((l) => l !== layer);
        };
      },
      block: (isBlocked: KeyBlock) => {
        blocksRef.current.add(isBlocked);

        return () => {
          blocksRef.current.delete(isBlocked);
        };
      },
    }),
    [],
  );

  const dispatchRef = useRef((press: KeyPress): "blocked" | "handled" | "unhandled" => {
    for (const isBlocked of blocksRef.current) {
      if (isBlocked(press)) return "blocked";
    }

    const topLayer = layersRef.current.at(-1);
    const kept = focusedControlKeeps(press.target, press.key);

    const handlers = Array.from(registryRef.current.values())
      .filter(
        (s) =>
          s.key === press.key && (!s.layer || s.layer === topLayer) && !(kept && s.yieldToFocus),
      )
      .sort((a, b) => b.priority - a.priority);

    for (const shortcut of handlers) {
      if (shortcut.handler() === true) return "handled";
    }

    return "unhandled";
  });

  useEffect(() => {
    if (process.env.EXPO_OS !== "web" || typeof window === "undefined") return;

    const handleKeyDown = (e: WebKeyboardEvent) => {
      const result = dispatchRef.current(e);

      // window capture comes before every bubbling keydown listener, so stopping here blocks them too
      if (result !== "unhandled") e.stopPropagation();

      if (result === "handled") e.preventDefault();
    };

    window.addEventListener("keydown", handleKeyDown, true);
    return () => window.removeEventListener("keydown", handleKeyDown, true);
  }, []);

  useEffect(() => {
    if (process.env.EXPO_OS === "web") return;

    const subscription = BackHandler.addEventListener(
      "hardwareBackPress",
      () =>
        dispatchRef.current({
          key: "Escape",
          altKey: false,
          metaKey: false,
          ctrlKey: false,
          target: null,
        }) !== "unhandled",
    );

    return () => subscription.remove();
  }, []);

  return <KeyboardContext.Provider value={value}>{children}</KeyboardContext.Provider>;
}
