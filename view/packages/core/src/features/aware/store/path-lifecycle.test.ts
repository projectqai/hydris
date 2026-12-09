import { beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../../lib/api/use-entity-mutation", () => ({
  pushPath: vi.fn(),
  updateDrawing: vi.fn(),
}));

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn() } }));
vi.mock("../../../lib/api/world-client", () => ({
  worldClient: { watchEntities: vi.fn(), getLocalNode: vi.fn(), getEntity: vi.fn() },
}));

import type { EditKind } from "@hydris/map-engine/types";
import { toast } from "@hydris/ui/lib/sonner";

import { pushPath } from "../../../lib/api/use-entity-mutation";
import { arrivedPathIds, TOOL } from "../utils/map-paths";
import { useEntityStore } from "./entity-store";
import { selectDrawingId, useMapModeStore } from "./map-mode-store";
import { saveFinished } from "./save-finished";

const POINT = { type: "coordinate", position: { lat: 1, lng: 2 } } as const;

// These tests cover the local path lifecycle only. Persistence and read-back
// are exercised separately without mocking the serializer.
type Tool = {
  tool: EditKind;
  pointsToFinish: number;
};

const TOOLS: Tool[] = [
  { tool: "range", pointsToFinish: 2 },
  { tool: "circle", pointsToFinish: 2 },
  { tool: "rb-circle", pointsToFinish: 2 },
  { tool: "rectangle", pointsToFinish: 3 },
  { tool: "freeform", pointsToFinish: 3 },
];

const paths = () => useMapModeStore.getState().paths;

async function placeAll(current: Tool) {
  useMapModeStore.getState().toggleTool(current.tool);
  for (let i = 0; i < current.pointsToFinish; i++) {
    await saveFinished(useMapModeStore.getState().placePoint(POINT));
  }

  if (selectDrawingId(useMapModeStore.getState())) {
    await saveFinished(useMapModeStore.getState().finish());
  }
}

describe.each(TOOLS)("placing a $tool", (current) => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(pushPath).mockResolvedValue("entity-1");
    useMapModeStore.setState(useMapModeStore.getInitialState(), true);
    useEntityStore.setState({ entities: new Map() });
  });

  it("discards a path that finishes before it has enough points", async () => {
    useMapModeStore.getState().toggleTool(current.tool);
    await saveFinished(useMapModeStore.getState().placePoint(POINT));

    expect(useMapModeStore.getState().finish()).toBeNull();
    expect(paths()).toHaveLength(0);
    expect(selectDrawingId(useMapModeStore.getState())).toBeNull();
  });

  it("drops its local copy once the entity comes back", async () => {
    await placeAll(current);
    const [path] = paths();

    expect(arrivedPathIds(paths(), (id) => id === path!.savedAs)).toEqual([path!.id]);
    expect(arrivedPathIds(paths(), () => false)).toEqual([]);
  });

  it("discards the local shape and names it when the push fails", async () => {
    vi.mocked(pushPath).mockRejectedValue(new Error("network unavailable"));
    await placeAll(current);

    expect(paths()).toHaveLength(0);
    expect(toast.error).toHaveBeenCalledWith(
      `Failed to save ${TOOL[current.tool].label}: network unavailable`,
    );
  });
});

describe("an idle map", () => {
  beforeEach(() => useMapModeStore.setState(useMapModeStore.getInitialState(), true));

  it("ignores a point when no tool is armed", () => {
    expect(useMapModeStore.getState().placePoint(POINT)).toBeNull();
    expect(paths()).toEqual([]);
  });
});
