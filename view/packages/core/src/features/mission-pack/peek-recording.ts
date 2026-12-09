import ReactNativeBlobUtil from "react-native-blob-util";

import { type McapSummary, type RangeReader, readMcapSummary } from "../../lib/mcap-summary";
import type { PickedFile } from "../../lib/use-file-picker";

function base64Bytes(b64: string): Uint8Array {
  const s = atob(b64);
  const out = new Uint8Array(s.length);

  for (let i = 0; i < s.length; i++) out[i] = s.charCodeAt(i);

  return out;
}

async function rangeReader(p: PickedFile): Promise<{ read: RangeReader; size: number }> {
  if (p.kind === "web") {
    return {
      size: p.file.size,
      read: async (start, end) => new Uint8Array(await p.file.slice(start, end).arrayBuffer()),
    };
  }

  const path = p.uri.startsWith("content://") ? p.uri : p.uri.replace(/^file:\/\//, "");
  const size = p.size ?? Number((await ReactNativeBlobUtil.fs.stat(path)).size);
  let n = 0;

  return {
    size,
    read: async (start, end) => {
      const tmp = `${ReactNativeBlobUtil.fs.dirs.CacheDir}/peek-${Date.now()}-${n++}`;

      try {
        await ReactNativeBlobUtil.fs.slice(path, tmp, start, end);

        return base64Bytes(await ReactNativeBlobUtil.fs.readFile(tmp, "base64"));
      } finally {
        await ReactNativeBlobUtil.fs.unlink(tmp).catch(() => {});
      }
    },
  };
}

/** a recording's summary, null when it has none; throws when it cannot be read */
export async function peekRecording(p: PickedFile): Promise<McapSummary | null> {
  const { read, size } = await rangeReader(p);

  return readMcapSummary(read, size);
}
