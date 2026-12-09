import { create } from "@bufbuild/protobuf";
import { type Entity, EntitySchema } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

// the transport module loads react-native, which node cannot parse
vi.mock("../../../lib/api/world-client", () => ({ worldClient: {} }));

import { useEntityStore } from "../store/entity-store";
import { diffHistory } from "./history-frame";
import { mapBaseLayer } from "./offline-basemap";

const BERLIN_TILES = "/tiles/berlin/{z}/{x}/{y}.png";

const berlin = create(EntitySchema, {
  id: "basemap-berlin",
  mapLayer: { source: { case: "tiles", value: { url: BERLIN_TILES } } },
});

const radar = create(EntitySchema, {
  id: "radar-1",
  geo: { latitude: 52.52, longitude: 13.4 },
});

async function showRecorded(live: Entity[], recorded: Entity[]) {
  useEntityStore.setState({ entities: new Map(live.map((entity) => [entity.id, entity])) });

  const { entities, applyHistory } = useEntityStore.getState();

  applyHistory(diffHistory(entities, recorded, 1_000));
  await vi.advanceTimersByTimeAsync(16);
}

beforeEach(() => {
  vi.useFakeTimers();
  useEntityStore.getState().reset();
});

afterEach(() => {
  useEntityStore.getState().reset();
  vi.useRealTimers();
});

describe("mapBaseLayer while a recorded instant is shown", () => {
  it("keeps the node's offline basemap the instant lacks", async () => {
    await showRecorded([berlin, radar], [radar]);

    expect(useEntityStore.getState().historyAt).toBe(1_000);
    expect(mapBaseLayer("basemap-berlin", "street")).toBe(BERLIN_TILES);
  });

  it("draws the online layer when the node no longer has the basemap", async () => {
    await showRecorded([radar], [berlin, radar]);

    expect(mapBaseLayer("basemap-berlin", "street")).toBe("street");
  });
});
