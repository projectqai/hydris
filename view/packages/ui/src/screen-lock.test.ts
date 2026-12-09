// @vitest-environment jsdom
import { describe, expect, it } from "vitest";

import { isBlockedWhileLocked } from "./screen-lock";

function press(key: string, target: EventTarget | null, mods: { metaKey?: boolean } = {}) {
  return { key, target, altKey: false, ctrlKey: false, metaKey: mods.metaKey ?? false };
}

function roleButton(label: string) {
  const element = document.createElement("div");
  element.setAttribute("role", "button");
  element.textContent = label;
  document.body.append(element);

  return element;
}

describe("isBlockedWhileLocked", () => {
  it("lets Enter and Space press a focused button outside the locked content", () => {
    const acknowledge = roleButton("ACKNOWLEDGE");

    expect(isBlockedWhileLocked(press("Enter", acknowledge))).toBe(false);
    expect(isBlockedWhileLocked(press(" ", acknowledge))).toBe(false);
  });

  it("blocks Enter on a native button", () => {
    expect(isBlockedWhileLocked(press("Enter", document.createElement("button")))).toBe(true);
  });

  it("blocks other keys on a focused button", () => {
    const acknowledge = roleButton("ACKNOWLEDGE");

    expect(isBlockedWhileLocked(press("ArrowLeft", acknowledge))).toBe(true);
    expect(isBlockedWhileLocked(press("Tab", acknowledge))).toBe(true);
    expect(isBlockedWhileLocked(press("Escape", acknowledge))).toBe(true);
  });

  it("blocks Enter when no button has focus", () => {
    const field = document.createElement("input");

    expect(isBlockedWhileLocked(press("Enter", document.body))).toBe(true);
    expect(isBlockedWhileLocked(press("Enter", field))).toBe(true);
    expect(isBlockedWhileLocked(press("Enter", null))).toBe(true);
  });

  it("lets the palette shortcut through", () => {
    expect(isBlockedWhileLocked(press("k", document.body, { metaKey: true }))).toBe(false);
  });
});
