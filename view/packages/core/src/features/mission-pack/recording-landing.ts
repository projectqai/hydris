import { fromBinary } from "@bufbuild/protobuf";
import { HistoryIndexSchema } from "@projectqai/proto/history";

import type { McapChannel, McapSummary } from "../../lib/mcap-summary";
import type { ReviewFile } from "./history-import-store";

const SCHEMA_ANNOTATIONS = "foxglove.ImageAnnotations";

/** Whether the node makes a channel anew from the world instead of importing it: the image
 * annotations of a stream, in protobuf. */
export function isDerived({ schema, encoding, metadata }: McapChannel): boolean {
  const protobuf = encoding === "protobuf" || encoding === "";

  return protobuf && !!metadata.annotates && schema === SCHEMA_ANNOTATIONS;
}

export function describeRouting(name: string): string {
  return name === "" ? "Default channel" : name;
}

/** The query for importing a reviewed file (POST /history/import):
 * - skip: the foreign MCAP channels left out.
 * - channel: for a Hydris recording, the chosen routing channels. Omitted when all are chosen,
 *   which is the node's default.
 * - internal: whether entities without routing are imported. */
export function importQuery(file: ReviewFile): URLSearchParams {
  const q = new URLSearchParams();

  for (const c of file.channels ?? []) {
    if (!c.checked && !c.derived) q.append("skip", c.topic);
  }

  const r = file.routing;

  if (r) {
    if (r.channels.some((c) => !c.checked)) {
      for (const c of r.channels) if (c.checked) q.append("channel", c.name);
    }

    q.set("internal", r.internalChecked ? "1" : "0");
  }

  return q;
}

export function importsNothing(file: ReviewFile): boolean {
  // A derived channel is never chosen, so it does not count.
  if (file.channels !== null && !file.channels.some((c) => c.checked)) return true;

  const r = file.routing;

  if (!r) return false;

  // The node treats no channel as all of them, so a file with channels needs at least one chosen.
  if (r.channels.length > 0) return !r.channels.some((c) => c.checked);

  return r.internal && !r.internalChecked;
}

/** the routing channels and internal entities a recording's hydris/index
 * lists, all chosen; null without one (or when it cannot be read) */
export function routingOf(summary: McapSummary | null): ReviewFile["routing"] {
  if (!summary?.hydrisIndex) return null;

  try {
    const idx = fromBinary(HistoryIndexSchema, summary.hydrisIndex);

    return {
      channels: [...new Set(idx.routingChannels)].sort().map((name) => ({ name, checked: true })),
      internal: idx.internal,
      internalChecked: true,
    };
  } catch (err) {
    console.warn("[history] could not read the recording's index", err);

    return null;
  }
}
