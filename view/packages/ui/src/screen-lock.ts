import { createContext, useContext } from "react";

import type { KeyPress } from "./keyboard";

// the lock overlay blocks plain touches via the JS responder, but RNGH gestures run
// outside that system and still fire on native. each content gesture disables itself.
// on web, keys and text fields are blocked too, except the command palette and its shortcut, which unlock.
export const ScreenLockContext = createContext(false);

export function useIsScreenLocked() {
  return useContext(ScreenLockContext);
}

export function isPaletteShortcut(e: KeyPress) {
  return (e.metaKey || e.ctrlKey) && e.key === "k";
}

// A react-native-web Pressable with the button role stops propagation of Enter and Space, so these
// keys reach that button only. A native <button> does not, which is why only the role counts.
// See onKeyDown in react-native-web/dist/modules/usePressEvents/PressResponder.js.
function pressesFocusedButton(e: KeyPress) {
  if ((e.key !== "Enter" && e.key !== " ") || !(e.target instanceof HTMLElement)) return false;

  return e.target.getAttribute("role") === "button";
}

export function isBlockedWhileLocked(e: KeyPress) {
  return !isPaletteShortcut(e) && !pressesFocusedButton(e);
}
