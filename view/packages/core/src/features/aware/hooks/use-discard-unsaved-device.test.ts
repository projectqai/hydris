import { create } from "@bufbuild/protobuf";
import { type Entity, EntityChange, EntitySchema } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

const watchEntitiesMock = vi.fn();
const expireEntityMock = vi.fn();

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: {
    watchEntities: (...args: Parameters<typeof watchEntitiesMock>) => watchEntitiesMock(...args),
    expireEntity: (...args: Parameters<typeof expireEntityMock>) => expireEntityMock(...args),
    getLocalNode: () => new Promise(() => {}),
  },
}));

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn() } }));

import { useEntityStore } from "../store/entity-store";
import { discardUnsavedDevice } from "./use-discard-unsaved-device";

const RADAR_ID = "hydris.node-3.radar.9f2c41ab";

// each stream sends what it is given, then stays open
function streamSends(...entities: Entity[]) {
  const queue = entities.map((entity) => ({ entity, t: EntityChange.EntityChangeReplaced }));

  watchEntitiesMock.mockImplementation(() => ({
    [Symbol.asyncIterator]() {
      return this;
    },
    next: () => {
      const item = queue.shift();

      return item ? Promise.resolve({ value: item, done: false }) : new Promise(() => {});
    },
  }));
}

function radar(configured: boolean) {
  return create(EntitySchema, {
    id: RADAR_ID,
    label: "Radar north mast",
    device: { parent: "hydris.node-3", class: "radar" },
    ...(configured && { config: { version: 2n } }),
  });
}

beforeEach(() => {
  vi.useFakeTimers();
  useEntityStore.getState().reset();
  expireEntityMock.mockReset();
  expireEntityMock.mockResolvedValue({});
});

afterEach(() => {
  useEntityStore.getState().reset();
  vi.useRealTimers();
});

describe("discardUnsavedDevice", () => {
  it("keeps a configured device while a reconnect has not sent it again yet", async () => {
    streamSends(radar(true));
    useEntityStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(16);

    const { stopStream, startStream } = useEntityStore.getState();
    streamSends();
    stopStream();
    startStream();
    await vi.advanceTimersByTimeAsync(16);

    await discardUnsavedDevice(RADAR_ID);

    expect(expireEntityMock).not.toHaveBeenCalled();
  });

  it("deletes a device the live world holds without a configuration", async () => {
    streamSends(radar(false));
    useEntityStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(16);

    await discardUnsavedDevice(RADAR_ID);

    expect(expireEntityMock).toHaveBeenCalledWith({ id: RADAR_ID });
  });
});
