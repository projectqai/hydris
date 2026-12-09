type TestChannel = {
  topic: string;
  schema: string;
  /** the message encoding, "protobuf" when not given */
  encoding?: string;
  metadata?: Record<string, string>;
};

const HYDRIS_EXPORT_CHANNELS: TestChannel[] = [
  { topic: "hydris/world", schema: "world.EntityChangeBatch" },
  { topic: "evidence/acoustic", schema: "google.protobuf.BytesValue" },
  {
    topic: "hydris/stream/cam/video_frame",
    schema: "world.EntityChangeEvent",
    metadata: { entity: "cam", component: "video_frame" },
  },
];

/** A small MCAP for tests, laid out as a Hydris export writes it: header, a "hydris" metadata
 * record, a summary of a schema per channel and the channels (by default the world, a raw
 * channel, a stream's samples), the message count per channel, then the footer. Channel ids
 * count from 1 in the order given. */
export function mcapTestFile({
  channels = HYDRIS_EXPORT_CHANNELS,
  counts = [
    [1, 4n],
    [2, 3n],
  ],
}: {
  channels?: TestChannel[];
  /** channel id and its message count, as the statistics record lists them */
  counts?: [number, bigint][];
} = {}): Uint8Array<ArrayBuffer> {
  const out: number[] = [];
  const u8 = (b: number[], v: number) => b.push(v & 0xff);
  const u16 = (b: number[], v: number) => b.push(v & 0xff, (v >> 8) & 0xff);

  const u32 = (b: number[], v: number) => {
    for (let i = 0; i < 4; i++) b.push((v >>> (8 * i)) & 0xff);
  };

  const u64 = (b: number[], v: bigint) => {
    for (let i = 0n; i < 8n; i++) b.push(Number((v >> (8n * i)) & 0xffn));
  };

  const str = (b: number[], s: string) => {
    const e = [...new TextEncoder().encode(s)];

    u32(b, e.length);
    b.push(...e);
  };

  const map = (b: number[], m: Record<string, string>) => {
    const body: number[] = [];

    for (const [k, v] of Object.entries(m)) {
      str(body, k);
      str(body, v);
    }

    u32(b, body.length);
    b.push(...body);
  };

  const record = (op: number, body: number[]) => {
    u8(out, op);
    u64(out, BigInt(body.length));
    out.push(...body);
  };

  out.push(0x89, 0x4d, 0x43, 0x41, 0x50, 0x30, 0x0d, 0x0a);
  const header: number[] = [];

  str(header, "");
  str(header, "test");
  record(0x01, header);
  const metaAt = out.length;
  const meta: number[] = [];

  str(meta, "hydris");
  map(meta, { recording: "d5ccca70f7484d99", node: "node-1" });
  record(0x0c, meta);
  const metaLen = out.length - metaAt;

  const summaryStart = out.length;

  const schema = (id: number, name: string) => {
    const b: number[] = [];

    u16(b, id);
    str(b, name);
    str(b, "protobuf");
    u32(b, 0);
    record(0x03, b);
  };

  for (const [i, c] of channels.entries()) schema(i + 1, c.schema);

  for (const [i, c] of channels.entries()) {
    const b: number[] = [];

    u16(b, i + 1);
    u16(b, i + 1);
    str(b, c.topic);
    str(b, c.encoding ?? "protobuf");
    map(b, c.metadata ?? {});
    record(0x04, b);
  }

  const stats: number[] = [];

  u64(stats, 7n);
  u16(stats, channels.length);
  u32(stats, channels.length);
  u32(stats, 0);
  u32(stats, 1);
  u32(stats, 1);
  u64(stats, 1_000_000_000n);
  u64(stats, 4_000_000_000n);
  const countBytes: number[] = [];

  for (const [id, n] of counts) {
    u16(countBytes, id);
    u64(countBytes, n);
  }

  u32(stats, countBytes.length);
  stats.push(...countBytes);
  record(0x0b, stats);
  const mi: number[] = [];

  u64(mi, BigInt(metaAt));
  u64(mi, BigInt(metaLen));
  str(mi, "hydris");
  record(0x0d, mi);

  const footer: number[] = [];

  u64(footer, BigInt(summaryStart));
  u64(footer, 0n);
  u32(footer, 0);
  record(0x02, footer);
  out.push(0x89, 0x4d, 0x43, 0x41, 0x50, 0x30, 0x0d, 0x0a);

  return new Uint8Array(out);
}
