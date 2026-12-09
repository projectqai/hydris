import { create } from "@bufbuild/protobuf";
import { TimestampSchema } from "@bufbuild/protobuf/wkt";
import { AudioComponentSchema } from "@projectqai/proto/samples";
import { describe, expect, it } from "vitest";

import { artifactPath } from "./artifact-path";

const lifetime = {
  $typeName: "world.Lifetime" as const,
  from: create(TimestampSchema, { seconds: 1793282558n, nanos: 381088541 }),
};

describe("artifactPath", () => {
  it("is the artifact alone while live", () => {
    expect(artifactPath({ id: "a b", lifetime }, false, false)).toBe("/artifacts/a%20b");
  });

  it("asks for the artifact as it lived, to the ns, while the history is shown", () => {
    expect(artifactPath({ id: "x", lifetime }, true, false)).toBe(
      "/artifacts/x?at=1793282558381088541",
    );
  });

  it("mixes audio of many channels to one to play it, not to download it", () => {
    const audio = create(AudioComponentSchema, { channels: 16, sampleRate: 48000 });
    expect(artifactPath({ id: "x", audio }, false, true)).toBe("/artifacts/x?mix=mono&normalize=1");
    expect(artifactPath({ id: "x", audio }, false, false)).toBe("/artifacts/x");
    const stereo = create(AudioComponentSchema, { channels: 2, sampleRate: 48000 });
    expect(artifactPath({ id: "x", audio: stereo }, false, true)).toBe("/artifacts/x");
  });
});
