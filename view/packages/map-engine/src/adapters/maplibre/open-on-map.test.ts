import { describe, expect, it } from "vitest";

import { nextOpenOnMap, NOTHING_OPEN, type OpenOnMap, type OpenOnMapEvent } from "./open-on-map";

const play = (...events: OpenOnMapEvent[]) =>
  events.reduce((open, event) => nextOpenOnMap(open, event), NOTHING_OPEN);

const shown = (open: OpenOnMap) => ({
  group: open.group?.rootId ?? null,
  stack: open.stack ? [...open.stack.offsets.keys()] : null,
});

const spread = new Map<string, [number, number]>([
  ["track.k", [0, -90]],
  ["track.m", [77.94, 45]],
  ["track.q", [-77.94, 45]],
]);

const otherSpread = new Map<string, [number, number]>([
  ["track.w", [0, -90]],
  ["track.x", [0, 90]],
]);

const openGroup = (rootId: string, fittedZoom: number | null): OpenOnMapEvent => ({
  type: "group-opened",
  rootId,
  fittedZoom,
});

const zoomed = (zoom: number): OpenOnMapEvent => ({ type: "zoomed", zoom });

describe("an open group", () => {
  it("closes at its own zoom limit, not at the limit of the group open before it", () => {
    const onOneSpot = play(openGroup("truck.7", 16.4), openGroup("person.3", null), zoomed(11.6));

    expect(shown(onOneSpot).group).toBe("person.3");

    const spreadOut = play(openGroup("truck.7", 16.4), openGroup("relay.2", 12.7));

    expect(shown(nextOpenOnMap(spreadOut, zoomed(10.3))).group).toBe("relay.2");
    expect(shown(nextOpenOnMap(spreadOut, zoomed(9.8))).group).toBe(null);
  });

  it("with its parts on one spot, stays open however far the map zooms out", () => {
    expect(shown(play(openGroup("person.3", null), zoomed(2.4))).group).toBe("person.3");
  });

  it("stays open for a click on its root or a part, and closes for a click on any other marker", () => {
    const opened = play(openGroup("truck.7", 16.4));

    const clicked = (id: string, parentId?: string) =>
      shown(nextOpenOnMap(opened, { type: "entity-clicked", id, parentId })).group;

    expect(clicked("truck.7")).toBe("truck.7");
    expect(clicked("truck.7.cam", "truck.7")).toBe("truck.7");
    expect(clicked("relay.2.cam", "relay.2")).toBe(null);
    expect(clicked("track.k")).toBe(null);
  });

  it("closes on a cluster click", () => {
    expect(shown(play(openGroup("truck.7", 16.4), { type: "cluster-clicked" })).group).toBe(null);
  });
});

describe("a stack spread", () => {
  const spreadAt = (zoom: number, offsets = spread): OpenOnMapEvent => ({
    type: "stack-spread",
    offsets,
    zoom,
  });

  it("replaced by another spread, closes at the zoom limit of the new one", () => {
    const replaced = play(spreadAt(15.6), spreadAt(11.3, otherSpread), zoomed(9.4));

    expect(shown(replaced).stack).toEqual(["track.w", "track.x"]);
  });

  it("stays open through marker and cluster clicks and through a group closing", () => {
    const opened = play(
      openGroup("truck.7", null),
      spreadAt(15.6),
      { type: "cluster-clicked" },
      openGroup("relay.2", 12.7),
      { type: "entity-clicked", id: "truck.7", parentId: undefined },
      openGroup("person.3", null),
      { type: "group-hidden", rootId: "person.3" },
    );

    expect(shown(opened)).toEqual({ group: null, stack: ["track.k", "track.m", "track.q"] });
  });

  it("and a group stay open together, each to its own zoom limit", () => {
    const both = play(openGroup("relay.2", 12.7), spreadAt(15.6));

    expect(shown(both)).toEqual({ group: "relay.2", stack: ["track.k", "track.m", "track.q"] });
    expect(shown(nextOpenOnMap(both, zoomed(11.5)))).toEqual({ group: "relay.2", stack: null });
  });
});

it("an empty-map click closes whatever is open", () => {
  const spreadEvent: OpenOnMapEvent = { type: "stack-spread", offsets: spread, zoom: 15.6 };
  const cleared: OpenOnMapEvent = { type: "map-cleared" };
  const closed = { group: null, stack: null };

  expect(shown(play(openGroup("truck.7", null), spreadEvent, cleared))).toEqual(closed);
  expect(shown(play(openGroup("truck.7", null), cleared))).toEqual(closed);
  expect(shown(play(spreadEvent, cleared))).toEqual(closed);
});

it("keeps the same value when nothing opens or closes", () => {
  const nothing = play();

  const opened = play(openGroup("relay.2", 12.7), {
    type: "stack-spread",
    offsets: spread,
    zoom: 15.6,
  });

  expect(nextOpenOnMap(nothing, zoomed(3.2))).toBe(nothing);
  expect(nextOpenOnMap(nothing, { type: "map-cleared" })).toBe(nothing);
  expect(nextOpenOnMap(nothing, { type: "cluster-clicked" })).toBe(nothing);
  expect(nextOpenOnMap(opened, zoomed(13.4))).toBe(opened);
  expect(nextOpenOnMap(opened, { type: "group-hidden", rootId: "truck.7" })).toBe(opened);
  expect(
    nextOpenOnMap(opened, { type: "entity-clicked", id: "relay.2.cam", parentId: "relay.2" }),
  ).toBe(opened);
});
