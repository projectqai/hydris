import { create } from "@bufbuild/protobuf";
import { EntityComponent } from "@projectqai/proto/components";
import { EntitySchema, MediaStreamProtocol, MediaStreamRole } from "@projectqai/proto/world";
import { describe, expect, it } from "vitest";

import { getCameraFeeds, streamEntityIdOf } from "./camera-feeds";

const entity = create(EntitySchema, {
  id: "cam-1",
  camera: {
    streams: [
      {
        label: "Main",
        protocol: MediaStreamProtocol.MediaStreamProtocolRtsp,
        role: MediaStreamRole.MediaStreamRoleMain,
      },
      {
        label: "Web",
        protocol: MediaStreamProtocol.MediaStreamProtocolIframe,
        url: "https://www.youtube.com/embed/x",
      },
      {
        label: "Snapshot",
        protocol: MediaStreamProtocol.MediaStreamProtocolImage,
        role: MediaStreamRole.MediaStreamRoleSnapshot,
      },
      {
        label: "Sub",
        protocol: MediaStreamProtocol.MediaStreamProtocolRtsp,
        role: MediaStreamRole.MediaStreamRoleSub,
      },
    ],
  },
  video: { codec: "avc1" },
});

const children = [
  create(EntitySchema, {
    id: "cam-1.sub",
    device: { parent: "cam-1" },
    video: { codec: "avc1" },
  }),
  create(EntitySchema, {
    id: "cam-1.thermal",
    label: "Thermal",
    device: { parent: "cam-1" },
    stream: { streams: [{ component: EntityComponent.EntityComponentImage }] },
  }),
  create(EntitySchema, { id: "cam-1.lens", device: { parent: "cam-1" } }),
  create(EntitySchema, { id: "cam-2.sub", device: { parent: "cam-2" }, video: {} }),
];

describe("camera feeds", () => {
  it("names the entity a stream is written to by its role", () => {
    const [main, , snapshot, sub] = entity.camera!.streams;
    expect(streamEntityIdOf("cam-1", main!)).toBe("cam-1");
    expect(streamEntityIdOf("cam-1", sub!)).toBe("cam-1.sub");
    expect(streamEntityIdOf("cam-1", snapshot!)).toBe("cam-1.snapshot");
  });

  it("lists every stream with its entity and component, then the other stream entities", () => {
    expect(
      getCameraFeeds(entity, children).map(({ stream, index, entityId, component, embedUrl }) => [
        stream.label,
        index,
        entityId,
        component,
        embedUrl,
      ]),
    ).toEqual([
      ["Main", 0, "cam-1", "video_frame", undefined],
      ["Web", 1, undefined, "video_frame", "https://www.youtube.com/embed/x"],
      ["Snapshot", 2, undefined, "image", undefined],
      ["Sub", 3, "cam-1.sub", "video_frame", undefined],
      ["Thermal", -1, "cam-1.thermal", "image", undefined],
    ]);
  });

  it("plays a declared stream before anything streams: reading starts it", () => {
    const quiet = create(EntitySchema, {
      id: "cam-3",
      camera: {
        streams: [{ label: "Main" }, { label: "Sub", role: MediaStreamRole.MediaStreamRoleSub }],
      },
    });

    const feeds = getCameraFeeds(quiet);
    expect(feeds[0]?.entityId).toBe("cam-3");
    // the sub stream's entity does not exist yet
    expect(feeds[1]?.entityId).toBeUndefined();
  });

  it("plays an entity's frames under the first stream written to it, the later ones under none", () => {
    // three streams without a role and a second sub stream; the engine pulls the first of each entity
    const many = create(EntitySchema, {
      id: "cam-4",
      camera: {
        streams: [
          { label: "Wide", protocol: MediaStreamProtocol.MediaStreamProtocolIframe, url: "x" },
          { label: "Day", protocol: MediaStreamProtocol.MediaStreamProtocolRtsp },
          { label: "Low", role: MediaStreamRole.MediaStreamRoleSub },
          { label: "Night", protocol: MediaStreamProtocol.MediaStreamProtocolRtsp },
          { label: "Low 2", role: MediaStreamRole.MediaStreamRoleSub },
          { label: "Gate", protocol: MediaStreamProtocol.MediaStreamProtocolMjpeg },
        ],
      },
    });

    const kids = [
      create(EntitySchema, { id: "cam-4.sub", device: { parent: "cam-4" }, video: {} }),
    ];

    expect(getCameraFeeds(many, kids).map((feed) => [feed.stream.label, feed.entityId])).toEqual([
      ["Wide", undefined],
      ["Day", "cam-4"],
      ["Low", "cam-4.sub"],
      ["Night", undefined],
      ["Low 2", undefined],
      ["Gate", undefined],
    ]);
  });

  it("has no feeds without a camera", () => {
    expect(getCameraFeeds(create(EntitySchema, { id: "x" }))).toEqual([]);
    expect(getCameraFeeds(undefined)).toEqual([]);
  });
});
