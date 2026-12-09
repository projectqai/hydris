import { create } from "@bufbuild/protobuf";
import type { Entity } from "@projectqai/proto/world";
import { EntityChange, EntitySchema } from "@projectqai/proto/world";
import { describe, expect, it } from "vitest";

import { classifyEvent } from "./process-events";

const Replaced = EntityChange.EntityChangeReplaced;
const Updated = EntityChange.EntityChangeUpdated;
const Expired = EntityChange.EntityChangeExpired;
const Unobserved = EntityChange.EntityChangeUnobserved;

function entity(id: string): Entity {
  return {
    id,
    geo: { latitude: 0, longitude: 0, altitude: 0 },
    symbol: { milStd2525C: "SFGPU------" },
  } as Entity;
}

function classify(events: Array<{ entity?: Entity; t: EntityChange }>) {
  const updates = new Map<string, Entity>();
  const deletes = new Set<string>();
  for (const event of events) {
    classifyEvent(event, updates, deletes, new Map(), () => {});
  }
  return { updates, deletes };
}

describe("classifyEvent", () => {
  it("skips events with no entity", () => {
    const { updates, deletes } = classify([{ entity: undefined, t: Updated }]);
    expect(updates.size).toBe(0);
    expect(deletes.size).toBe(0);
  });

  it("skips events with empty entity id", () => {
    const { updates, deletes } = classify([{ entity: { id: "" } as Entity, t: Updated }]);
    expect(updates.size).toBe(0);
    expect(deletes.size).toBe(0);
  });

  it("Unobserved events land in deletes", () => {
    const { updates, deletes } = classify([{ entity: entity("a"), t: Unobserved }]);
    expect(deletes.has("a")).toBe(true);
    expect(updates.has("a")).toBe(false);
  });

  it("delete then re-add — ends in updates", () => {
    const { updates, deletes } = classify([
      { entity: entity("a"), t: Expired },
      { entity: entity("a"), t: Replaced },
    ]);
    expect(updates.has("a")).toBe(true);
    expect(deletes.has("a")).toBe(false);
  });

  it("update then expire — ends in deletes", () => {
    const { updates, deletes } = classify([
      { entity: entity("a"), t: Replaced },
      { entity: entity("a"), t: Expired },
    ]);
    expect(updates.has("a")).toBe(false);
    expect(deletes.has("a")).toBe(true);
  });

  it("a diff replaces the components it carries and keeps the others", () => {
    const held = create(EntitySchema, {
      id: "a",
      label: "first",
      symbol: { milStd2525C: "SFGPU" },
    });

    const diff = create(EntitySchema, { id: "a", label: "moved on" });

    const { updates } = classify([
      { entity: held, t: Replaced },
      { entity: diff, t: Updated },
    ]);

    expect(updates.get("a")?.label).toBe("moved on");
    expect(updates.get("a")?.symbol?.milStd2525C).toBe("SFGPU");
  });

  it("a replaced entity takes the place of the copy held, also after a delete", () => {
    const sent: Entity = { ...entity("a"), label: "whole" };

    const { updates, deletes } = classify([
      { entity: entity("a"), t: Replaced },
      { entity: entity("b"), t: Expired },
      { entity: sent, t: EntityChange.EntityChangeReplaced },
      { entity: entity("b"), t: EntityChange.EntityChangeReplaced },
    ]);

    expect(updates.get("a")).toBe(sent);
    expect(updates.has("b")).toBe(true);
    expect(deletes.has("b")).toBe(false);
  });

  it("fetches the whole entity for a diff of one it does not hold, never storing the diff", () => {
    const updates = new Map<string, Entity>();
    const refetched: string[] = [];
    const diff = create(EntitySchema, { id: "a", label: "only the label" });

    classifyEvent({ entity: diff, t: Updated }, updates, new Set(), new Map(), (id) =>
      refetched.push(id),
    );

    expect(updates.has("a")).toBe(false);
    expect(refetched).toEqual(["a"]);
  });

  it("unhandled changeType 0 — ignored", () => {
    const { updates, deletes } = classify([{ entity: entity("a"), t: 0 }]);
    expect(updates.size).toBe(0);
    expect(deletes.size).toBe(0);
  });
});
