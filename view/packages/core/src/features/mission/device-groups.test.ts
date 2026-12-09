import { create } from "@bufbuild/protobuf";
import type { Entity } from "@projectqai/proto/world";
import { DeviceState, EntitySchema } from "@projectqai/proto/world";
import { describe, expect, it } from "vitest";

import { getSourcesState } from "./provider-state";
import { createDeviceGroupsSelector, type DeviceGroups } from "./sources";

function service(id: string): Entity {
  return create(EntitySchema, { id, label: id, device: { state: DeviceState.DeviceStateActive } });
}

function device(id: string, parent: string, label = id): Entity {
  return create(EntitySchema, {
    id,
    label,
    device: { parent, state: DeviceState.DeviceStateActive },
  });
}

function track(id: string, latitude: number): Entity {
  return create(EntitySchema, { id, label: id, geo: { latitude, longitude: 4.17 } });
}

// a store as the app has it: one map mutated in place, each write announced by the next change
function store(initial: Entity[]) {
  const entities = new Map(initial.map((e) => [e.id, e]));

  let lastChange = {
    version: 1,
    updatedIds: new Set<string>(),
    deletedIds: new Set<string>(),
    leftIds: new Set<string>(),
    fullClear: true,
  };

  return {
    state: () => ({ entities, lastChange }),
    write(updates: Entity[], deletes: string[] = []) {
      for (const id of deletes) entities.delete(id);

      for (const e of updates) entities.set(e.id, e);

      lastChange = {
        version: lastChange.version + 1,
        updatedIds: new Set(updates.map((e) => e.id)),
        deletedIds: new Set(deletes),
        leftIds: new Set(),
        fullClear: false,
      };
    },
    // a seek to an instant the entities are not in
    leave(ids: string[]) {
      for (const id of ids) entities.delete(id);

      lastChange = {
        version: lastChange.version + 1,
        updatedIds: new Set(),
        deletedIds: new Set(),
        leftIds: new Set(ids),
        fullClear: false,
      };
    },
    // a reconnect empties the same map before the snapshot arrives
    clear() {
      entities.clear();
      lastChange = {
        version: lastChange.version + 1,
        updatedIds: new Set(),
        deletedIds: new Set(),
        leftIds: new Set(),
        fullClear: true,
      };
    },
  };
}

function labels(groups: DeviceGroups): Record<string, string[]> {
  return Object.fromEntries(
    [...groups.services.values()].map((g) => [
      g.serviceId,
      g.devices.map((d) => d.label ?? d.id).sort(),
    ]),
  );
}

describe("createDeviceGroupsSelector", () => {
  const initial = () => [
    service("svc-radar"),
    device("radar-north", "svc-radar"),
    device("radar-south", "svc-radar"),
    track("trk-4", 51.93),
  ];

  it("keeps the same groups while only non-devices change", () => {
    const s = store(initial());
    const select = createDeviceGroupsSelector();
    const first = select(s.state());
    s.write([track("trk-4", 51.94), track("trk-9", 51.88)]);

    expect(select(s.state())).toBe(first);
  });

  it("shows a changed device", () => {
    const s = store(initial());
    const select = createDeviceGroupsSelector();
    select(s.state());
    s.write([device("radar-south", "svc-radar", "radar-south (degraded)")]);

    expect(labels(select(s.state()))).toEqual({
      "svc-radar": ["radar-north", "radar-south (degraded)"],
    });
  });

  it("shows a new device and drops a deleted one", () => {
    const s = store(initial());
    const select = createDeviceGroupsSelector();
    select(s.state());
    s.write([device("radar-east", "svc-radar")]);

    expect(labels(select(s.state()))["svc-radar"]).toEqual([
      "radar-east",
      "radar-north",
      "radar-south",
    ]);

    s.write([], ["radar-north"]);

    expect(labels(select(s.state()))["svc-radar"]).toEqual(["radar-east", "radar-south"]);
  });

  it("drops a device that is not in the recorded instant shown", () => {
    const s = store(initial());
    const select = createDeviceGroupsSelector();
    select(s.state());
    s.leave(["radar-south", "trk-4"]);

    expect(labels(select(s.state()))).toEqual({ "svc-radar": ["radar-north"] });
  });

  it("drops an entity that stops being a device", () => {
    const s = store(initial());
    const select = createDeviceGroupsSelector();
    select(s.state());
    s.write([track("radar-north", 51.9)]);

    expect(labels(select(s.state()))["svc-radar"]).toEqual(["radar-south"]);
  });

  it("groups again after a change it did not see", () => {
    const s = store(initial());
    const select = createDeviceGroupsSelector();
    select(s.state());
    s.write([device("radar-east", "svc-radar")]);
    s.write([track("trk-4", 51.95)]);

    expect(labels(select(s.state()))["svc-radar"]).toContain("radar-east");
  });

  it("groups again after the store is cleared", () => {
    const s = store(initial());
    const select = createDeviceGroupsSelector();
    select(s.state());
    s.clear();

    expect(labels(select(s.state()))).toEqual({});
  });
});

describe("getSourcesState on selected groups", () => {
  const setUpService = () =>
    create(EntitySchema, {
      id: "svc-radar",
      label: "svc-radar",
      device: { state: DeviceState.DeviceStateActive },
      config: {},
    });

  const failed = (id: string) =>
    create(EntitySchema, {
      id,
      label: id,
      device: { parent: "svc-radar", state: DeviceState.DeviceStateFailed },
    });

  it("keeps the state while only non-devices change", () => {
    const s = store([setUpService(), device("radar-north", "svc-radar")]);
    const select = createDeviceGroupsSelector();
    const first = getSourcesState(select(s.state()), true);
    s.write([track("trk-4", 51.94)]);

    expect(getSourcesState(select(s.state()), true)).toBe(first);
  });

  it("shows a device that failed", () => {
    const s = store([setUpService(), device("radar-north", "svc-radar")]);
    const select = createDeviceGroupsSelector();

    expect(getSourcesState(select(s.state()), true)?.variant).toBe("success");

    s.write([failed("radar-north")]);

    expect(getSourcesState(select(s.state()), true)?.variant).toBe("alert");
  });

  it("shows a lost connection", () => {
    const s = store([setUpService(), device("radar-north", "svc-radar")]);
    const select = createDeviceGroupsSelector();

    expect(getSourcesState(select(s.state()), true)?.variant).toBe("success");
    expect(getSourcesState(select(s.state()), false)?.variant).toBe("default");
  });
});
