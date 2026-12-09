// @vitest-environment jsdom

import { KeyboardProvider } from "@hydris/ui/keyboard";
import { Point } from "@ngageoint/grid-js";
import { UTM } from "@ngageoint/mgrs-js";
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { Platform } from "react-native";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { useMapEngineStore } from "../store/map-engine-store";
import { useMapStore } from "../store/map-store";
import { GoToView } from "./command-palette/views/go-to-view";
import { CoordinateEntryModal } from "./coordinate-entry-modal";

vi.mock("nativewind", () => ({ useColorScheme: () => ({ colorScheme: "dark" }) }));

vi.mock("lucide-react-native", () => ({
  ClipboardPaste: () => null,
  MapPin: () => null,
  X: () => null,
}));

// The controls barrel also loads reanimated and gesture-handler, which do not import under Node.
vi.mock("@hydris/ui/controls", async () => {
  const { ControlInput } = await import("../../../../../ui/src/controls/control-input");
  const { ControlButton } = await import("../../../../../ui/src/controls/control-button");

  return { ControlInput, ControlButton };
});

// The keyboard controller reaches into React Native's own source, which does not import under Node.
vi.mock("react-native-keyboard-controller", () => ({
  KeyboardController: { dismiss: vi.fn(), setFocusTo: vi.fn() },
  FocusedInputEvents: { addListener: () => ({ remove: () => {} }) },
  KeyboardToolbar: Object.assign(() => null, {
    Group: ({ children }: { children: unknown }) => children,
  }),
}));

const addresses = [
  { place_id: 19, display_name: "North Gate, Hilltown, Valley", lat: "47.31", lon: "8.57" },
  { place_id: 83, display_name: "River Dock, Eastbank, Coast", lat: "-27.83", lon: "98.46" },
  { place_id: 42, display_name: "West Ridge, Lowtown, Basin", lat: "61.23", lon: "-3.82" },
];

let container: HTMLDivElement;
let root: Root;
const onClose = vi.fn();
const onApply = vi.fn();

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubEnv("EXPO_OS", "web");
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  // Node leaves localStorage undefined without --localstorage-file, and AsyncStorage on web writes to it.
  vi.stubGlobal("localStorage", sessionStorage);
  vi.stubGlobal("fetch", vi.fn().mockResolvedValue({ ok: true, json: async () => addresses }));
  vi.clearAllMocks();
  useMapEngineStore.setState({
    flyToTarget: null,
    currentView: { lat: 0, lng: 0, zoom: 11 },
    currentViewport: { width: 960, height: 640 },
  });
  useMapStore.setState({ coordEntryFormat: "latlng" });
  container = document.createElement("div");
  document.body.append(container);
  root = createRoot(container);
});

afterEach(async () => {
  await act(async () => root.unmount());
  container.remove();
  vi.restoreAllMocks();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});

async function renderGoTo(autoFocus = true) {
  await act(async () =>
    root.render(
      createElement(KeyboardProvider, null, createElement(GoToView, { onClose, autoFocus })),
    ),
  );
  await act(() => vi.advanceTimersByTimeAsync(100));
}

async function renderModal() {
  await act(async () =>
    root.render(
      createElement(
        KeyboardProvider,
        null,
        createElement(CoordinateEntryModal, {
          initial: { latitude: 47.31, longitude: 8.57, altitude: 731 },
          onApply,
          onClose,
        }),
      ),
    ),
  );
}

function input(label: string) {
  const element = container.querySelector(`input[aria-label="${label}"]`);

  if (!(element instanceof HTMLInputElement)) throw new Error(`Missing input: ${label}`);

  return element;
}

function action(label = "Go to coordinates") {
  const element = container.querySelector(`[aria-label="${label}"]`);

  if (!(element instanceof HTMLElement)) throw new Error(`Missing action: ${label}`);

  return element;
}

async function click(element: Element | null) {
  if (!(element instanceof HTMLElement)) throw new Error("Missing click target");
  await act(async () => {
    element.focus();
    element.click();
  });
}

async function tab(format: string) {
  await click(container.querySelector(`[data-testid="tab-${format}"]`));
  await act(() => vi.advanceTimersByTimeAsync(100));
}

async function type(label: string, value: string) {
  const element = input(label);
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    setter.call(element, value);
    element.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

async function key(value: string) {
  await act(async () => {
    document.activeElement?.dispatchEvent(
      new KeyboardEvent("keydown", {
        key: value,
        bubbles: true,
        cancelable: true,
      }),
    );
  });
}

async function search() {
  await renderGoTo();
  await type("Address", "harbour");
  await act(() => vi.advanceTimersByTimeAsync(300));
}

function selectedAddress(name: string) {
  const field = input("Address");
  const selected = container.querySelector('[role="option"][aria-selected="true"]');
  expect(selected?.textContent).toContain(name);
  expect(selected?.id).toBe(field.getAttribute("aria-activedescendant"));
  expect(container.querySelectorAll('[aria-selected="true"]')).toHaveLength(1);
  expect(document.getElementById(field.getAttribute("aria-controls")!)?.getAttribute("role")).toBe(
    "listbox",
  );
}

describe("Go to focus", () => {
  it("focuses Address on entry and the active coordinate field on format changes", async () => {
    await renderGoTo();
    expect(document.activeElement).toBe(input("Address"));
    await tab("mgrs");
    expect(document.activeElement).toBe(input("MGRS grid reference"));
    await tab("latlng");
    expect(document.activeElement).toBe(input("Latitude"));
    await tab("address");
    expect(document.activeElement).toBe(input("Address"));
  });

  it("leaves focus alone when autoFocus is disabled", async () => {
    await renderGoTo(false);
    expect(document.activeElement).not.toBe(input("Address"));
    await tab("latlng");
    expect(document.activeElement).not.toBe(input("Latitude"));
  });

  it("skips automatic focus on Android", async () => {
    vi.spyOn(Platform, "OS", "get").mockReturnValue("android");
    await renderGoTo();
    expect(document.activeElement).not.toBe(input("Address"));
    await tab("latlng");
    expect(document.activeElement).not.toBe(input("Latitude"));
  });

  it("cancels pending focus when unmounted", async () => {
    const focus = vi.spyOn(HTMLElement.prototype, "focus");
    await act(async () =>
      root.render(
        createElement(
          KeyboardProvider,
          null,
          createElement(GoToView, { onClose, autoFocus: true }),
        ),
      ),
    );
    await act(async () => root.render(null));
    expect(vi.getTimerCount()).toBe(0);
    await act(() => vi.advanceTimersByTimeAsync(100));
    expect(focus).not.toHaveBeenCalled();
  });
});

describe("address selection", () => {
  it("keeps input focus, the announced option and action in sync", async () => {
    await search();
    expect(input("Address").getAttribute("role")).toBe("combobox");
    expect(input("Address").getAttribute("aria-expanded")).toBe("true");
    selectedAddress("North Gate");
    await key("ArrowDown");
    selectedAddress("River Dock");
    await key("ArrowDown");
    selectedAddress("West Ridge");
    await key("ArrowUp");
    selectedAddress("River Dock");
    expect(document.activeElement).toBe(input("Address"));
    await key("Enter");
    expect(useMapEngineStore.getState().flyToTarget).toMatchObject({ lat: -27.83, lng: 98.46 });
    expect(onClose).toHaveBeenCalledOnce();
  });

  it("selects by pointer then returns keyboard control to the input", async () => {
    await search();
    const options = container.querySelectorAll('[role="option"]');
    await click(options[2]!);
    selectedAddress("West Ridge");
    expect(document.activeElement).toBe(input("Address"));
    await key("ArrowUp");
    selectedAddress("River Dock");
    await click(action());
    expect(useMapEngineStore.getState().flyToTarget).toMatchObject({ lat: -27.83, lng: 98.46 });
  });

  it("ignores arrows and Enter typed into another input", async () => {
    await search();
    const otherInput = document.createElement("input");
    document.body.append(otherInput);

    try {
      await act(async () => otherInput.focus());
      await key("ArrowDown");
      selectedAddress("North Gate");
      await key("Enter");
      expect(useMapEngineStore.getState().flyToTarget).toBeNull();
      expect(onClose).not.toHaveBeenCalled();
    } finally {
      otherInput.remove();
    }
  });

  it("clears the active option and disables the action when the query changes", async () => {
    await search();
    await key("ArrowDown");
    await type("Address", "another place");
    expect(input("Address").hasAttribute("aria-activedescendant")).toBe(false);
    expect(input("Address").getAttribute("aria-expanded")).toBe("false");
    expect(container.querySelectorAll('[role="option"]')).toHaveLength(0);
    expect(action().getAttribute("aria-disabled")).toBe("true");
    await click(action());
    expect(useMapEngineStore.getState().flyToTarget).toBeNull();
    await act(() => vi.advanceTimersByTimeAsync(300));
    selectedAddress("North Gate");
  });
});

describe("shared coordinate fields", () => {
  it("keeps Go to formats independent and submits from a field", async () => {
    await renderGoTo();
    await tab("latlng");
    await type("Latitude", "47.31, 8.57");
    await tab("mgrs");
    expect(input("MGRS grid reference").value).toBe("");
    await type("MGRS grid reference", "32TMT64");
    await tab("latlng");
    expect(input("Latitude").value).toBe("47.31");
    expect(input("Longitude").value).toBe("8.57");
    await key("Enter");
    expect(useMapEngineStore.getState().flyToTarget).toMatchObject({ lat: 47.31, lng: 8.57 });
  });

  it("converts modal coordinates, preserves altitude and submits edited fields", async () => {
    await renderModal();
    await tab("mgrs");
    expect(input("MGRS grid reference").value).toBe("32TMT6749839703");
    await type("MGRS grid reference", "32TMT64");
    await tab("latlng");

    const point = UTM.from(
      Point.degrees(Number(input("Longitude").value), Number(input("Latitude").value)),
    );

    expect(point.getEasting()).toBeCloseTo(465_000, 0);
    expect(point.getNorthing()).toBeCloseTo(5_245_000, 0);
    expect(input("Altitude in meters").value).toBe("731");
    await type("Latitude", "-27.83, 98.46, 87");
    await act(async () => input("Longitude").focus());
    await key("Enter");
    expect(onApply).toHaveBeenCalledExactlyOnceWith({
      latitude: -27.83,
      longitude: 98.46,
      altitude: 87,
    });
  });

  it("on Android, submits the modal only from its button but Go to from a field", async () => {
    vi.spyOn(Platform, "OS", "get").mockReturnValue("android");
    await renderModal();
    await type("Latitude", "-27.83, 98.46, 87");
    await act(async () => input("Longitude").focus());
    await key("Enter");
    expect(onApply).not.toHaveBeenCalled();
    await click(action("Apply coordinates"));
    expect(onApply).toHaveBeenCalledExactlyOnceWith({
      latitude: -27.83,
      longitude: 98.46,
      altitude: 87,
    });
    await renderGoTo();
    await tab("latlng");
    await type("Latitude", "61.23, -3.82");
    await act(async () => input("Longitude").focus());
    await key("Enter");
    expect(useMapEngineStore.getState().flyToTarget).toMatchObject({ lat: 61.23, lng: -3.82 });
  });
});
