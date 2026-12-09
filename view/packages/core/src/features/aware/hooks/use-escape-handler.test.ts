import { create } from "@bufbuild/protobuf";
import { EntitySchema } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const harness = vi.hoisted(() => ({
  escape: null as (() => boolean) | null,
  windows: [] as unknown[],
  closeAllPIP: vi.fn(),
}));

vi.mock("../../../lib/api/world-client", () => ({ worldClient: {} }));

vi.mock("@hydris/ui/keyboard", () => ({
  useKeyboardShortcut: (_key: string, handler: () => boolean) => {
    harness.escape = handler;
  },
}));

vi.mock("../pip-context", () => ({
  usePIPContext: () => ({ windows: harness.windows, closeAllPIP: harness.closeAllPIP }),
}));

import { useMapEngineStore } from "../store/map-engine-store";
import {
  attachModeFader,
  selectEditingEntityId,
  selectIsPlacing,
  useMapModeStore,
} from "../store/map-mode-store";
import { useSelectionStore } from "../store/selection-store";
import { registerOpenMapMenu } from "./map-menu-escape";
import {
  type EscapeSnapshot,
  type EscapeStep,
  resolveEscape,
  useEscapeHandler,
} from "./use-escape-handler";

const A = { type: "coordinate", position: { lat: 51.913, lng: -1.734 } } as const;
const B = { type: "coordinate", position: { lat: 52.407, lng: -1.218 } } as const;
const C = { type: "coordinate", position: { lat: 52.118, lng: -1.403 } } as const;

const tower = create(EntitySchema, {
  id: "tower-3",
  geo: { latitude: 52.407, longitude: -1.218 },
});

const pickers = { entityPickerOpen: false, widgetPickerOpen: false };

const closeEntityPicker = vi.fn(() => {
  pickers.entityPickerOpen = false;
});

const closeWidgetPicker = vi.fn(() => {
  pickers.widgetPickerOpen = false;
});

function pressEscape() {
  useEscapeHandler({ ...pickers, closeEntityPicker, closeWidgetPicker });

  if (!harness.escape) throw new Error("Escape handler was not registered");

  return harness.escape();
}

const map = () => useMapModeStore.getState();

const fades: (() => void)[] = [];
let detachFader: (() => void) | null = null;

function withFader() {
  detachFader = attachModeFader({ in: () => {}, out: (_kind, done) => fades.push(done) });
}

function pressEscapeAndFade() {
  const started = fades.length;
  const taken = pressEscape();

  for (const done of fades.slice(started)) done();

  return taken;
}

function startEdit() {
  map().enter({
    kind: "edit",
    entityId: "shape-7",
    shape: { kind: "freeform", points: [A, B, C] },
  });
}

beforeEach(() => {
  useMapModeStore.setState(useMapModeStore.getInitialState(), true);
  useMapEngineStore.setState(useMapEngineStore.getInitialState(), true);
  useSelectionStore.getState().clearSelection();
  pickers.entityPickerOpen = false;
  pickers.widgetPickerOpen = false;
  closeEntityPicker.mockClear();
  closeWidgetPicker.mockClear();
  harness.escape = null;
  harness.windows = [];
  harness.closeAllPIP.mockClear();
});

afterEach(() => {
  detachFader?.();
  detachFader = null;
  fades.length = 0;
});

describe("the Escape order", () => {
  const APPROVED: EscapeStep[] = [
    "entity-picker",
    "widget-picker",
    "map-menu",
    "placement",
    "edit",
    "path",
    "bullseye-placing",
    "swap",
    "customize",
    "placed-bullseye",
    "pip",
    "selection",
    "viewed",
  ];

  it.each([
    ["an edit", "edit", startEdit],
    ["an armed range", "path", () => map().toggleTool("range")],
    ["an armed drawing", "path", () => map().toggleTool("circle")],
    ["bullseye placing", "bullseye-placing", () => map().toggleTool("bullseye")],
  ] as const)("closes one thing per press, top first, with %s", (_mode, modeStep, arm) => {
    withFader();
    map().enter({ kind: "customize" });
    map().toggleSwapSource("pane-2");
    map().enter({ kind: "placement", entity: tower });
    arm();
    useMapModeStore.setState({ bullseye: { lat: 52.118, lng: -1.403 } });
    let menuOpen = true;

    const state = (): EscapeSnapshot => ({
      ...pickers,
      mapMenuOpen: menuOpen,
      map: map(),
      pipOpen: harness.windows.length > 0,
      selectedEntityId: useSelectionStore.getState().selectedEntityId,
      viewedEntityId: useSelectionStore.getState().viewedEntityId,
    });

    pickers.entityPickerOpen = true;
    pickers.widgetPickerOpen = true;
    harness.windows = [{ id: "pip-1" }];
    harness.closeAllPIP.mockImplementation(() => {
      harness.windows = [];
    });
    useSelectionStore.getState().select("trk-4");

    const unregister = registerOpenMapMenu(() => {
      menuOpen = false;
      unregister();
    });

    const walked: (EscapeStep | null)[] = [];

    for (let press = 0; press <= APPROVED.length && walked.at(-1) !== null; press += 1) {
      walked.push(resolveEscape(state()));
      expect(pressEscapeAndFade(), "Escape always takes the key").toBe(true);
    }

    expect(walked).toEqual([...APPROVED.filter((step) => !isOtherMode(step, modeStep)), null]);
  });
});

function isOtherMode(step: EscapeStep, modeStep: EscapeStep) {
  return (step === "edit" || step === "path" || step === "bullseye-placing") && step !== modeStep;
}

describe("each Escape step", () => {
  it("leaves a placement without flying back", () => {
    useMapEngineStore.setState({ currentView: { lat: 52.407, lng: -1.218, zoom: 9 } });
    map().enter({ kind: "placement", entity: tower, options: { recenter: true } });
    const flownTo = useMapEngineStore.getState().flyToTarget;

    pressEscape();

    expect(selectIsPlacing(map())).toBe(false);
    expect(useMapEngineStore.getState().flyToTarget, "no fly back").toBe(flownTo);
  });

  it.each(["trk-4", null])("discards an edit before the selection %s", (selected) => {
    useSelectionStore.getState().select(selected);
    startEdit();
    map().movePoint("shape-7", 1, C);

    pressEscape();

    expect(selectEditingEntityId(map()), "the edit ends").toBeNull();
    expect(map().finish(), "nothing is left to save").toBeNull();
    expect(useSelectionStore.getState().selectedEntityId).toBe(selected);
  });

  it("closes video windows, then the selection, then the viewed entity", () => {
    harness.windows = [{ id: "pip-1" }];
    useSelectionStore.getState().select("trk-4");

    pressEscape();
    expect(harness.closeAllPIP).toHaveBeenCalledOnce();

    harness.windows = [];
    pressEscape();
    expect(useSelectionStore.getState()).toMatchObject({
      selectedEntityId: null,
      viewedEntityId: "trk-4",
    });

    pressEscape();
    expect(useSelectionStore.getState().viewedEntityId).toBeNull();
  });
});
