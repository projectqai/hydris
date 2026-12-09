import { describe, expect, it } from "vitest";

import { createRowCache, NO_ROWS } from "./stable-rows";

type Row = { id: string; position: number[]; label: string };

const row = (id: string, lng: number, lat: number, label = id): Row => ({
  id,
  position: [lng, lat],
  label,
});

describe("createRowCache", () => {
  it("hands out the new rows when a position moves", () => {
    const keep = createRowCache();
    keep("points", [row("a", 4.17, 51.95), row("b", 4.21, 51.99)]);
    const moved = [row("a", 4.17, 51.95), row("b", 4.21, 51.9901)];

    expect(keep("points", moved)).toBe(moved);
  });

  it("hands out the new rows when one is added or removed", () => {
    const keep = createRowCache();
    keep("points", [row("a", 4.17, 51.95)]);
    const added = [row("a", 4.17, 51.95), row("b", 4.21, 51.99)];

    expect(keep("points", added)).toBe(added);

    const removed = [row("b", 4.21, 51.99)];

    expect(keep("points", removed)).toBe(removed);
  });

  it("keeps each layer's rows apart", () => {
    const keep = createRowCache();
    const points = keep("points", [row("a", 4.17, 51.95)]);
    const labels = [row("a", 4.17, 51.95)];

    expect(keep("labels", labels)).toBe(labels);
    expect(keep("points", [row("a", 4.17, 51.95)])).toBe(points);
  });

  it("gives every empty layer the shared empty array", () => {
    const keep = createRowCache();

    expect(keep("points", [])).toBe(NO_ROWS);
    expect(keep("labels", [])).toBe(NO_ROWS);
  });
});
