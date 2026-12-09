import { create as createProto } from "@bufbuild/protobuf";
import type { LayoutNode } from "@hydris/ui/layout/types";
import type { Entity } from "@projectqai/proto/world";
import { EntityChangeResponseSchema, EntitySchema } from "@projectqai/proto/world";
import { beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

vi.mock("../../../lib/api/world-client", () => ({
  baseUrl: "http://localhost:50051",
  worldClient: {
    push: vi.fn(),
    getLocalNode: vi.fn(),
    listEntities: vi.fn(),
    watchEntities: vi.fn(),
    getEntity: vi.fn(),
  },
}));

const { useEntityStore } = await import("./entity-store");
const { diffHistory } = await import("../utils/history-frame");
const { useMissionKitStore } = await import("./mission-kit-store");
const { worldClient } = await import("../../../lib/api/world-client");

const NODE_ID = "node.test";

function makeMissionKitNode(layouts: Record<string, string>): Entity {
  return createProto(EntitySchema, {
    id: NODE_ID,
    device: { node: { mission: { layouts } } },
  });
}

function pushNodeEntity(node: Entity) {
  const entities = new Map<string, Entity>();
  entities.set(node.id, node);
  useEntityStore.setState({ entities });
}

describe("mission-kit store: dedup + reset behavior", () => {
  beforeEach(() => {
    useMissionKitStore.getState().reset();
    useMissionKitStore.setState({ nodeId: NODE_ID });
    useEntityStore.setState({ entities: new Map() });
  });

  it("reset + re-import of the same pack re-applies layouts", () => {
    const layoutJSON = JSON.stringify({
      name: "Inspect",
      tree: { type: "pane", id: "p1", content: { type: "empty" } },
    });

    pushNodeEntity(makeMissionKitNode({ inspect: layoutJSON }));
    expect(useMissionKitStore.getState().layouts.inspect).toBeDefined();

    useMissionKitStore.getState().reset();
    expect(useMissionKitStore.getState().layouts).toEqual({});

    useMissionKitStore.setState({ nodeId: NODE_ID });
    pushNodeEntity(makeMissionKitNode({ inspect: layoutJSON }));

    expect(useMissionKitStore.getState().layouts.inspect).toBeDefined();
  });

  it("applies no layouts from a recorded instant, and the live ones again back at live", async () => {
    const tree = { type: "pane", id: "p1", content: { type: "empty" } };

    const live = createProto(EntitySchema, {
      id: NODE_ID,
      device: {
        node: { mission: { layouts: { watch: JSON.stringify({ name: "Watch", tree }) } } },
      },
    });

    const recorded = createProto(EntitySchema, {
      id: NODE_ID,
      device: {
        node: { mission: { layouts: { patrol: JSON.stringify({ name: "Patrol", tree }) } } },
      },
    });

    pushNodeEntity(live);
    const { entities, applyHistory, resumeLive } = useEntityStore.getState();
    applyHistory(diffHistory(entities, [recorded], Date.UTC(2026, 10, 16, 6, 5)));
    onTestFinished(resumeLive);
    await new Promise((shown) => requestAnimationFrame(shown));

    expect(Object.keys(useMissionKitStore.getState().layouts)).toEqual(["watch"]);

    resumeLive();

    expect(Object.keys(useMissionKitStore.getState().layouts)).toEqual(["watch"]);
  });

  it("identical MissionKit pushed twice fires the store once, regardless of key order", () => {
    const emptyTree = { type: "pane", id: "p", content: { type: "empty" } };
    const layoutA = JSON.stringify({ name: "A", tree: emptyTree });
    const layoutB = JSON.stringify({ name: "B", tree: emptyTree });

    let fireCount = 0;
    const unsub = useMissionKitStore.subscribe(() => {
      fireCount++;
    });

    try {
      pushNodeEntity(makeMissionKitNode({ a: layoutA, b: layoutB }));
      pushNodeEntity(makeMissionKitNode({ b: layoutB, a: layoutA }));
      expect(fireCount).toBe(1);
    } finally {
      unsub();
    }
  });
});

describe("mission-kit store: save preserves sibling device fields", () => {
  beforeEach(() => {
    useMissionKitStore.getState().reset();
    useEntityStore.setState({ entities: new Map() });
    vi.mocked(worldClient.push).mockReset();
    vi.mocked(worldClient.push).mockResolvedValue(
      createProto(EntityChangeResponseSchema, { accepted: true }),
    );
  });

  it("re-sends node hardware + mission metadata, changing only layouts", async () => {
    const seeded = createProto(EntitySchema, {
      id: NODE_ID,
      device: { node: { hostname: "edge-01", mission: { entityCount: 42, packVersion: "1.2.3" } } },
    });
    pushNodeEntity(seeded);
    useMissionKitStore.setState({ nodeId: NODE_ID });

    const tree: LayoutNode = { type: "pane", id: "p1", content: { type: "empty" } };
    await useMissionKitStore.getState().save("inspect", "Inspect", tree);

    const pushedNode = vi.mocked(worldClient.push).mock.calls[0]![0].changes?.[0]?.device?.node;
    expect(pushedNode?.hostname).toBe("edge-01");
    expect(pushedNode?.mission?.entityCount).toBe(42);
    expect(pushedNode?.mission?.packVersion).toBe("1.2.3");
    expect(Object.keys(pushedNode?.mission?.layouts ?? {})).toEqual(["inspect"]);
  });

  it("re-sends the live node while a recorded instant is shown", async () => {
    pushNodeEntity(
      createProto(EntitySchema, { id: NODE_ID, device: { node: { hostname: "edge-02" } } }),
    );
    useMissionKitStore.setState({ nodeId: NODE_ID });

    const { entities, applyHistory, resumeLive } = useEntityStore.getState();

    const recorded = createProto(EntitySchema, {
      id: NODE_ID,
      device: { node: { hostname: "edge-01-old", mission: { packVersion: "0.9.0" } } },
    });

    applyHistory(diffHistory(entities, [recorded], Date.UTC(2026, 10, 16, 6, 5)));
    onTestFinished(resumeLive);
    await new Promise((shown) => requestAnimationFrame(shown));

    const tree: LayoutNode = { type: "pane", id: "p1", content: { type: "empty" } };
    await useMissionKitStore.getState().save("inspect", "Inspect", tree);

    const pushedNode = vi.mocked(worldClient.push).mock.lastCall?.[0].changes?.[0]?.device?.node;
    expect(pushedNode?.hostname).toBe("edge-02");
    expect(pushedNode?.mission?.packVersion).toBeUndefined();
  });
});
