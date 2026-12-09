import { describe, expect, it } from "vitest";

import { readMcapSummary } from "./mcap-summary";
import { mcapTestFile } from "./mcap-test-file";

describe("readMcapSummary", () => {
  it("reads the channels, their counts and the span from the summary alone", async () => {
    const file = mcapTestFile();
    const reads: [number, number][] = [];

    const sum = await readMcapSummary(async (s, e) => {
      reads.push([s, e]);

      return file.slice(s, e);
    }, file.length);

    expect(sum?.channels.map((c) => [c.topic, c.schema, c.messages])).toEqual([
      ["hydris/world", "world.EntityChangeBatch", 4],
      ["evidence/acoustic", "google.protobuf.BytesValue", 3],
      ["hydris/stream/cam/video_frame", "world.EntityChangeEvent", 0],
    ]);
    expect(sum?.channels[2]?.metadata).toEqual({ entity: "cam", component: "video_frame" });
    expect([sum?.messages, sum?.start, sum?.end]).toEqual([7, 1_000_000_000n, 4_000_000_000n]);
    // only the footer and the summary are read, never the header
    expect(reads.every(([s]) => s >= 8 + 9 + 12)).toBe(true);
  });

  it("is null for a file cut short before its summary", async () => {
    const file = mcapTestFile().slice(0, 100);
    expect(await readMcapSummary(async (s, e) => file.slice(s, e), file.length)).toBeNull();
  });

  describe("with a footer that points wrong", () => {
    // from the file's end: magic and footer, less the footer bytes before each field
    const SUMMARY_START_FROM_END = 8 + 29 - 9;
    const OFFSET_START_FROM_END = 8 + 29 - 17;

    function withFooter(file: Uint8Array, summaryStart: number, offsetStart: number) {
      const out = file.slice();
      const view = new DataView(out.buffer);

      view.setBigUint64(out.length - SUMMARY_START_FROM_END, BigInt(summaryStart), true);
      view.setBigUint64(out.length - OFFSET_START_FROM_END, BigInt(offsetStart), true);

      return out;
    }

    function summaryStartOf(file: Uint8Array) {
      return Number(
        new DataView(file.buffer).getBigUint64(file.length - SUMMARY_START_FROM_END, true),
      );
    }

    it("refuses to read most of a large file as its summary", async () => {
      const tail = withFooter(mcapTestFile(), 8, 0).slice(-(8 + 29));
      const size = 3_400_000_000;
      const asked: number[] = [];

      const read = async (s: number, e: number) => {
        asked.push(e - s);

        return s === size - tail.length ? tail : new Uint8Array();
      };

      await expect(readMcapSummary(read, size)).rejects.toThrow(/^mcap: /);
      expect(Math.max(...asked)).toBeLessThan(100_000_000);
    });

    it("refuses a summary that ends before it starts", async () => {
      const file = mcapTestFile();
      const start = summaryStartOf(file);
      const bad = withFooter(file, start, start - 40);

      await expect(readMcapSummary(async (s, e) => bad.slice(s, e), bad.length)).rejects.toThrow(
        /^mcap: /,
      );
    });
  });
});
