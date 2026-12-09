import { isFieldSet } from "@bufbuild/protobuf";
import type { EntityComponent } from "@projectqai/proto/components";
import {
  type DeviceComponent,
  DeviceState,
  type Entity,
  EntitySchema,
} from "@projectqai/proto/world";
import { describe, expect, expectTypeOf, it } from "vitest";

import { isAsset } from "../../../lib/api/use-track-utils";
import { entity, type EntityInit } from "../../../storybook/entities";
import { ENTITY_STREAM_FILTER, HISTORY_FILTER, LANE_FILTER } from "./entity-filters";

type Entry = { component?: number[]; id?: string };

// an entity with every component the lane asks for passes an entry that asks for some of them
const covers = (entry: Entry, lane: Entry) =>
  entry.id === undefined && (entry.component ?? []).every((c) => lane.component?.includes(c));

const has = (subject: Entity, component: EntityComponent) =>
  isFieldSet(subject, EntitySchema.fields.find((field) => field.number === component)!);

const passes = (subject: Entity, entry: Entry) =>
  (entry.component ?? []).every((component) => has(subject, component));

const PARTS = {
  device: { state: DeviceState.DeviceStateActive },
  symbol: { milStd2525C: "SFGPU-----" },
  geo: { latitude: 1, longitude: 2 },
} satisfies EntityInit;

describe("entity filters", () => {
  it("loads every entity the timeline gives a lane, live and in playback", () => {
    for (const [name, filter] of [
      ["stream", ENTITY_STREAM_FILTER],
      ["history", HISTORY_FILTER],
    ] as const) {
      for (const lane of LANE_FILTER.or) {
        const covered = filter.or.some((entry) => covers(entry, lane));

        expect({ name, lane, covered }).toEqual({ name, lane, covered: true });
      }
    }
  });

  it("gives a lane to every asset and to nothing else that neither detects nor tracks", () => {
    const parts = Object.entries(PARTS);

    expect(isAsset(entity("e", PARTS))).toBe(true);

    for (let mask = 0; mask < 1 << parts.length; mask++) {
      const chosen = parts.filter((_, bit) => mask & (1 << bit));
      const subject = entity("e", Object.fromEntries(chosen));
      const laned = LANE_FILTER.or.some((entry) => passes(subject, entry));
      const names = chosen.map(([name]) => name);

      expect({ names, laned }).toEqual({ names, laned: isAsset(subject) });
    }
  });

  it("keeps device.state required, since the lane filter cannot match on it", () => {
    expectTypeOf<DeviceComponent["state"]>().not.toBeNullable();
  });
});
