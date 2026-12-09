/** What an MCAP file holds, from its summary alone: the few kilobytes at its
 * end that list its channels, how many messages each has, and the time
 * they span (see https://mcap.dev/spec). The rest of the file is never
 * read, however large. A file cut short before its summary was written has
 * none and reads as null. */

export type McapChannel = {
  id: number;
  topic: string;
  /** the schema's name ("" without one), and how messages are encoded */
  schema: string;
  encoding: string;
  metadata: Record<string, string>;
  /** messages on it, when the file counts them */
  messages?: number;
};

export type McapSummary = {
  channels: McapChannel[];
  /** of all messages; ns since the epoch, when the file says */
  start?: bigint;
  end?: bigint;
  messages?: number;
  attachments: number;
  /** the bytes of the "hydris/index" attachment of a Hydris recording or
   * export (a world.HistoryIndex), when it has one */
  hydrisIndex?: Uint8Array;
};

export const HYDRIS_INDEX_ATTACHMENT = "hydris/index";

/** reads bytes [start, end) of the file */
export type RangeReader = (start: number, end: number) => Promise<Uint8Array>;

const MAGIC = [0x89, 0x4d, 0x43, 0x41, 0x50, 0x30, 0x0d, 0x0a];
const FOOTER = 1 + 8 + 8 + 8 + 4; // opcode, length, summary start, summary offset start, crc

// A summary is a few megabytes at most. A damaged footer must not pull the file into memory.
const MAX_READ = 64 * 1024 * 1024;

const OP = {
  footer: 0x02,
  schema: 0x03,
  channel: 0x04,
  attachment: 0x09,
  attachmentIndex: 0x0a,
  statistics: 0x0b,
} as const;

// TextDecoder is not in every JavaScript engine the app runs on.
function utf8(b: Uint8Array): string {
  let s = "";

  for (let i = 0; i < b.length; ) {
    const c = b[i++]!;
    let cp = c;

    if (c >= 0xf0)
      cp =
        ((c & 0x07) << 18) | ((b[i++]! & 0x3f) << 12) | ((b[i++]! & 0x3f) << 6) | (b[i++]! & 0x3f);
    else if (c >= 0xe0) cp = ((c & 0x0f) << 12) | ((b[i++]! & 0x3f) << 6) | (b[i++]! & 0x3f);
    else if (c >= 0xc0) cp = ((c & 0x1f) << 6) | (b[i++]! & 0x3f);
    s += String.fromCodePoint(cp);
  }

  return s;
}

class Cursor {
  private off = 0;
  private readonly view: DataView;

  constructor(private readonly b: Uint8Array) {
    this.view = new DataView(b.buffer, b.byteOffset, b.byteLength);
  }

  get left() {
    return this.b.byteLength - this.off;
  }

  private need(n: number) {
    if (n > this.left) throw new Error("mcap: record cut short");
  }

  u8() {
    this.need(1);

    return this.view.getUint8(this.off++);
  }

  u16() {
    this.need(2);
    const v = this.view.getUint16(this.off, true);
    this.off += 2;

    return v;
  }

  u32() {
    this.need(4);
    const v = this.view.getUint32(this.off, true);
    this.off += 4;

    return v;
  }

  u64() {
    this.need(8);
    const v = this.view.getBigUint64(this.off, true);
    this.off += 8;

    return v;
  }

  bytes(n: number) {
    this.need(n);
    const v = this.b.subarray(this.off, this.off + n);
    this.off += n;

    return v;
  }

  str() {
    return utf8(this.bytes(this.u32()));
  }

  strMap() {
    const c = new Cursor(this.bytes(this.u32()));
    const m: Record<string, string> = {};

    while (c.left > 0) {
      const k = c.str();
      m[k] = c.str();
    }

    return m;
  }
}

function* records(b: Uint8Array): Generator<[number, Cursor]> {
  const c = new Cursor(b);

  while (c.left >= 9) {
    const op = c.u8();
    const len = Number(c.u64());

    if (len > c.left) return;

    yield [op, new Cursor(c.bytes(len))];
  }
}

/** The offsets come from a file that may be damaged, so reads stay before the footer and small. */
function boundedReader(read: RangeReader, footerAt: number): RangeReader {
  return async (start, end) => {
    const outside = start < MAGIC.length || end < start || end > footerAt;

    if (outside || end - start > MAX_READ) throw new Error("mcap: the file's summary is damaged");

    return read(start, end);
  };
}

export async function readMcapSummary(
  readFile: RangeReader,
  size: number,
): Promise<McapSummary | null> {
  if (size < MAGIC.length * 2 + FOOTER) return null;

  const tail = await readFile(size - FOOTER - MAGIC.length, size);
  const read = boundedReader(readFile, size - FOOTER - MAGIC.length);

  if (MAGIC.some((v, i) => tail[FOOTER + i] !== v) || tail[0] !== OP.footer) return null;

  const footer = new Cursor(tail.subarray(9));
  const summaryStart = Number(footer.u64());
  const offsetStart = Number(footer.u64());

  if (summaryStart === 0) return null; // written without a summary

  const summaryEnd = offsetStart > 0 ? offsetStart : size - FOOTER - MAGIC.length;
  const summary = await read(summaryStart, summaryEnd);

  const schemas = new Map<number, string>();
  const channels: McapChannel[] = [];
  const out: McapSummary = { channels, attachments: 0 };
  let counts: Map<number, number> | undefined;
  let indexAt: [number, number] | undefined;

  for (const [op, c] of records(summary)) {
    switch (op) {
      case OP.schema: {
        const id = c.u16();
        schemas.set(id, c.str());
        break;
      }

      case OP.channel: {
        const id = c.u16();
        const schemaId = c.u16();
        const topic = c.str();
        const encoding = c.str();
        channels.push({ id, topic, schema: String(schemaId), encoding, metadata: c.strMap() });
        break;
      }

      case OP.statistics: {
        out.messages = Number(c.u64());
        c.u16(); // schemas
        c.u32(); // channels
        c.u32(); // attachments
        c.u32(); // metadata
        c.u32(); // chunks
        out.start = c.u64();
        out.end = c.u64();
        const m = new Cursor(c.bytes(c.u32()));
        counts = new Map();

        while (m.left > 0) counts.set(m.u16(), Number(m.u64()));

        break;
      }

      case OP.attachmentIndex: {
        out.attachments++;
        const off = Number(c.u64());
        const len = Number(c.u64());
        c.u64(); // log time
        c.u64(); // create time
        c.u64(); // data size

        if (c.str() === HYDRIS_INDEX_ATTACHMENT) indexAt = [off, off + len];

        break;
      }
    }
  }

  for (const ch of channels) {
    const id = Number(ch.schema);
    ch.schema = id === 0 ? "" : (schemas.get(id) ?? "");
    // The spec reads an empty map as "not counted". Writers that count leave out the channels
    // without messages.
    ch.messages = counts?.size ? (counts.get(ch.id) ?? 0) : undefined;
  }

  if (indexAt) {
    for (const [op, c] of records(await read(indexAt[0], indexAt[1]))) {
      if (op === OP.attachment) {
        c.u64(); // log time
        c.u64(); // create time
        c.str(); // name
        c.str(); // media type
        out.hydrisIndex = c.bytes(Number(c.u64())).slice();
      }
    }
  }

  return out;
}
