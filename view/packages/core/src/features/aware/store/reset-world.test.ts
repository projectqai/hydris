import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { type HistoryReplayResponse, HistoryReplayResponseSchema } from "@projectqai/proto/history";
import { EntitySchema, HardResetResponseSchema } from "@projectqai/proto/world";
import { beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: { hardReset: vi.fn(async () => ({})) },
  historyClient: {
    replay: vi.fn(),
    range: vi.fn(() => new Promise(() => {})),
    histogram: vi.fn(() => new Promise(() => {})),
  },
}));

// resetting goes live in the history store, which toasts
vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn(), info: vi.fn() } }));
vi.mock("@react-native-async-storage/async-storage", () => ({
  default: { removeItem: vi.fn(async () => undefined) },
}));

import { historyClient, worldClient } from "../../../lib/api/world-client";
import { useEntityStore } from "./entity-store";
import { useHistoryStore } from "./history-store";
import {
  type MapPath,
  selectActiveShape,
  selectArmedTool,
  selectIsCustomizing,
  selectIsPlacing,
  useMapModeStore,
} from "./map-mode-store";
import { resetWorld } from "./reset-world";
import { useSelectionStore } from "./selection-store";

const A = { type: "coordinate", position: { lat: 51.913, lng: -1.734 } } as const;
const B = { type: "coordinate", position: { lat: 52.407, lng: -1.218 } } as const;

const waiting: MapPath = { id: "7", kind: "range", points: [A, B], savedAs: "rb-7" };

describe("resetWorld", () => {
  beforeEach(() => {
    useMapModeStore.setState(useMapModeStore.getInitialState(), true);
  });

  // A bar left up over a deleted entity pushes it back as a stub on Confirm.
  it("stands placement down before waiting for the engine", async () => {
    let finishReset: (() => void) | undefined;
    vi.mocked(worldClient.hardReset).mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          finishReset = () => resolve(create(HardResetResponseSchema));
        }),
    );
    useMapModeStore
      .getState()
      .enter({ kind: "placement", entity: create(EntitySchema, { id: "tower-3" }) });

    const resetting = resetWorld();

    expect(selectIsPlacing(useMapModeStore.getState())).toBe(false);
    finishReset?.();
    await resetting;
  });

  it("clears the selection and every entity", async () => {
    useEntityStore.setState({ entities: new Map([["t1", create(EntitySchema, { id: "t1" })]]) });
    useSelectionStore.getState().select("t1");

    await resetWorld();

    expect(useSelectionStore.getState().selectedEntityId).toBeNull();
    expect(useEntityStore.getState().entities.size).toBe(0);
    expect(useEntityStore.getState().lastChange.fullClear).toBe(true);
  });

  // The armed tool is the person's, not the world's.
  it("keeps an armed drawing tool armed, on an empty path", async () => {
    useMapModeStore.getState().toggleTool("freeform");
    useMapModeStore.getState().placePoint(A);
    const before = selectActiveShape(useMapModeStore.getState());

    await resetWorld();

    const after = selectActiveShape(useMapModeStore.getState());
    expect(after).toMatchObject({ kind: "freeform", points: [] });
    expect(after?.id, "the restarted path is a new one").not.toBe(before?.id);
  });

  it("drops waiting paths, the placed bullseye, an edit and bullseye placing", async () => {
    useMapModeStore.setState({ paths: [waiting], bullseye: { lat: 51.913, lng: -1.734 } });
    useMapModeStore.getState().enter({
      kind: "edit",
      entityId: "shape-7",
      shape: { kind: "range", points: [A, B] },
    });

    await resetWorld();

    const state = useMapModeStore.getState();
    expect(state.paths, "waiting paths go").toEqual([]);
    expect(state.bullseye, "the placed bullseye goes").toBeNull();
    expect(state.mode.kind, "the edit ends").toBe("idle");

    useMapModeStore.getState().toggleTool("bullseye");
    await resetWorld();

    expect(selectArmedTool(useMapModeStore.getState()), "bullseye placing ends").toBeNull();
  });

  it("goes live first, so a recorded instant still on its way shows nothing in the new world", async () => {
    let reply: (answer: HistoryReplayResponse) => void = () => {};
    const answered = new Promise<HistoryReplayResponse>((resolve) => (reply = resolve));

    // the seek's snapshot comes from a paused replay whose one response is still on its way
    vi.mocked(historyClient.replay).mockReturnValueOnce(
      (async function* () {
        yield await answered;
      })(),
    );
    const asked = Date.now() - 4 * 60_000 - 13_000;
    useHistoryStore.getState().seek(asked);

    await resetWorld();
    reply(
      create(HistoryReplayResponseSchema, {
        at: timestampFromMs(asked),
        entities: [create(EntitySchema, { id: "recorded-9" })],
      }),
    );
    await new Promise((shown) => setTimeout(shown, 40));

    expect(useHistoryStore.getState().anchor).toBeNull();
    expect(useEntityStore.getState().historyAt).toBeNull();
    expect(useEntityStore.getState().entities.has("recorded-9")).toBe(false);
  });

  it("keeps Customize", async () => {
    useMapModeStore.getState().enter({ kind: "customize" });

    await resetWorld();

    expect(selectIsCustomizing(useMapModeStore.getState())).toBe(true);
  });
});
