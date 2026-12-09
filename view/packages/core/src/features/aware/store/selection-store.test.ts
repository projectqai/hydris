import { create } from "@bufbuild/protobuf";
import { EntitySchema } from "@projectqai/proto/world";
import { describe, expect, it } from "vitest";

import { canFollow } from "./selection-store";

describe("canFollow", () => {
  it("follows a positioned entity that is not a track", () => {
    const asset = create(EntitySchema, {
      id: "radar-1",
      geo: { latitude: 70.12, longitude: 23.4 },
    });

    expect(canFollow(asset)).toBe(true);
  });

  it("does not follow a track without a position", () => {
    const track = create(EntitySchema, { id: "trk-2", track: {} });

    expect(canFollow(track)).toBe(false);
  });
});
