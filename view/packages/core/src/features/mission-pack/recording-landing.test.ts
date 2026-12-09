import { create, toBinary } from "@bufbuild/protobuf";
import { HistoryIndexSchema } from "@projectqai/proto/history";
import { describe, expect, it } from "vitest";

import type { ReviewFile } from "./history-import-store";
import { importQuery, importsNothing, routingOf } from "./recording-landing";

describe("import options", () => {
  const file = (over: Partial<ReviewFile> = {}): ReviewFile => ({
    name: "n_history.mcap",
    attachments: 0,
    channels: [
      {
        topic: "hydris/world",
        schema: "world.EntityChangeBatch",
        derived: false,
        checked: true,
      },
      {
        topic: "evidence/acoustic",
        schema: "",
        derived: false,
        checked: false,
      },
      {
        topic: "stream/cam/v/detections",
        schema: "foxglove.ImageAnnotations",
        derived: true,
        checked: false,
      },
    ],
    routing: null,
    ...over,
  });

  it("reads the routing channels from the file's hydris/index, all chosen", () => {
    const idx = create(HistoryIndexSchema, { routingChannels: ["b", "", "b"], internal: true });
    expect(
      routingOf({ channels: [], attachments: 1, hydrisIndex: toBinary(HistoryIndexSchema, idx) }),
    ).toEqual({
      channels: [
        { name: "", checked: true },
        { name: "b", checked: true },
      ],
      internal: true,
      internalChecked: true,
    });
    expect(routingOf({ channels: [], attachments: 0 })).toBeNull();
  });

  it("skips foreign channels left out, never a derived one, and sends no source", () => {
    const q = importQuery(file());
    expect(q.getAll("skip")).toEqual(["evidence/acoustic"]);
    expect(q.has("source")).toBe(false);
    expect(q.has("channel")).toBe(false);
    expect(q.has("internal")).toBe(false);
  });

  it("sends the routing channels chosen, none when all are, and internal", () => {
    const all = importQuery(
      file({
        routing: {
          channels: [
            { name: "", checked: true },
            { name: "b", checked: true },
          ],
          internal: true,
          internalChecked: true,
        },
      }),
    );

    expect(all.has("channel")).toBe(false);
    expect(all.get("internal")).toBe("1");

    const some = importQuery(
      file({
        routing: {
          channels: [
            { name: "", checked: true },
            { name: "b", checked: false },
          ],
          internal: true,
          internalChecked: false,
        },
      }),
    );

    expect(some.getAll("channel")).toEqual([""]);
    expect(some.get("internal")).toBe("0");
    expect(some.toString()).toContain("channel=&");
  });

  it("knows when nothing of a file would be imported", () => {
    expect(importsNothing(file())).toBe(false);
    expect(
      importsNothing(
        file({
          routing: {
            channels: [{ name: "a", checked: false }],
            internal: true,
            internalChecked: true,
          },
        }),
      ),
    ).toBe(true);
    expect(
      importsNothing(file({ routing: { channels: [], internal: true, internalChecked: false } })),
    ).toBe(true);
    const none = file();
    none.channels = none.channels!.map((c) => ({ ...c, checked: false }));
    expect(importsNothing(none)).toBe(true);
  });
});
