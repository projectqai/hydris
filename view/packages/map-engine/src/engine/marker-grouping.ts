import { type GroupedMarker, type MarkerSource, passesMarkerFilter } from "../layers/marker-layers";
import type { Affiliation } from "../types";
import {
  AFFILIATION_NAME,
  type ClusterAnswer,
  type ClusterRows,
  FIRST_UNCLUSTERED_ZOOM,
  type GroupKind,
  groupKindAt,
  SINGLE,
} from "./cluster-logic";
import {
  type DrawnSide,
  foldsIntoRoot,
  idAt,
  type InputVersion,
  MARKER_FLAGS,
  sideCapacity,
  slotOf,
  symbolName,
  type TableSide,
} from "./entity-table";

// the membership of a slot that is no marker under this grouping, because it is ineligible, removed or unused
export const NOT_DRAWN = -2;

export type MarkerContext = {
  tracks: Record<Affiliation, boolean>;
  shapesVisible: boolean;
  detectionsVisible: boolean;
  clusteringEnabled: boolean;
  // drawn on their own whatever lies near them, such as the anchors of legible paths
  unclusteredIds: ReadonlySet<string>;
};

// A cluster answer installed for drawing, read by slot. It covers every slot of the side it was computed from.
export type InstalledAnswer = {
  version: InputVersion;
  zoom: number;
  kind: GroupKind;
  rows: ClusterRows;
  // for each slot, the row of the cluster holding it, or SINGLE, or NOT_DRAWN
  membership: Int32Array;
  // the symbol behind each group number, under "symbol"
  groupSymbols: readonly string[];
};

export type Grouping =
  | { kind: "clusters"; answer: InstalledAnswer }
  // every eligible marker stands alone, which needs no worker and so pairs with any version
  | { kind: "none"; reason: "clustering-off" | "street-zoom" | "worker-down" };

export function sameIds(a: ReadonlySet<string>, b: ReadonlySet<string>): boolean {
  return a.size === b.size && [...a].every((id) => b.has(id));
}

type GroupingRule = Extract<Grouping, { kind: "none" }> | { kind: "clusters" };

export function groupingRule(
  clusteringEnabled: boolean,
  integerZoom: number,
  workerUp: boolean,
): GroupingRule {
  if (!clusteringEnabled) return { kind: "none", reason: "clustering-off" };

  if (integerZoom >= FIRST_UNCLUSTERED_ZOOM) return { kind: "none", reason: "street-zoom" };

  if (!workerUp) return { kind: "none", reason: "worker-down" };

  return { kind: "clusters" };
}

// the request's points by slot, kept on this side to read the answer back
export type PendingRequest = {
  version: InputVersion;
  zoom: number;
  slots: Int32Array;
  capacity: number;
  groupSymbols: string[];
};

// One typed pass over a side finds the slots that are markers under this context and their cluster group. It
// is the one place that decides eligibility, for the worker's request and for drawing without clusters.
export function markerPoints(side: TableSide, context: MarkerContext, integerZoom: number) {
  const kind = groupKindAt(integerZoom);

  const filter = {
    ...context.tracks,
    shapesVisible: context.shapesVisible,
    detectionsVisible: context.detectionsVisible,
  };

  const forced = new Set<number>();

  for (const id of context.unclusteredIds) {
    const slot = slotOf(side, id);

    if (slot !== undefined) forced.add(slot);
  }

  const capacity = sideCapacity(side);
  const { flags, affiliation, symbol } = side;
  const slots = new Int32Array(capacity);
  const group = new Int32Array(capacity);
  const single = new Uint8Array(capacity);
  const groupSymbols: string[] = [];
  const groupOfSymbol = new Map<number, number>();
  let count = 0;

  for (let slot = 0; slot < capacity; slot++) {
    const bits = flags[slot]!;

    if (!(bits & MARKER_FLAGS.position)) continue;

    const folds =
      context.clusteringEnabled &&
      bits & MARKER_FLAGS.child &&
      foldsIntoRoot(side, slot) &&
      !forced.has(slot);

    if (folds) continue;

    const traits = {
      affiliation: AFFILIATION_NAME[affiliation[slot]!]!,
      hasSymbol: symbol[slot] !== 0,
      hasShape: !!(bits & MARKER_FLAGS.shape),
      isDetection: !!(bits & MARKER_FLAGS.detection),
    };

    if (!passesMarkerFilter(traits, filter)) continue;

    slots[count] = slot;
    single[count] = forced.has(slot) ? 1 : 0;

    if (kind === "symbol") {
      const code = symbol[slot]!;
      let number = groupOfSymbol.get(code);

      if (number === undefined) {
        number = groupSymbols.length;
        groupOfSymbol.set(code, number);
        // SAFETY: an eligible marker has a symbol, so its code names one
        groupSymbols.push(symbolName(side, code) as string);
      }

      group[count] = number;
    } else {
      group[count] = kind === "affiliation" ? affiliation[slot]! : 0;
    }

    count++;
  }

  return {
    slots: slots.slice(0, count),
    group: group.slice(0, count),
    single: single.slice(0, count),
    groupSymbols,
  };
}

export function buildClusterRequest(side: TableSide, context: MarkerContext, integerZoom: number) {
  const { slots, group, single, groupSymbols } = markerPoints(side, context, integerZoom);
  const { inputVersion: version } = side;
  const lat = new Float64Array(slots.length);
  const lng = new Float64Array(slots.length);

  for (let point = 0; point < slots.length; point++) {
    lat[point] = side.lat[slots[point]!]!;
    lng[point] = side.lng[slots[point]!]!;
  }

  const pending: PendingRequest = {
    version,
    zoom: integerZoom,
    slots,
    capacity: sideCapacity(side),
    groupSymbols,
  };

  return {
    request: {
      version,
      zoom: integerZoom,
      clustering: context.clusteringEnabled,
      lat,
      lng,
      group,
      single,
    },
    pending,
  };
}

export function answerBySlot(answer: ClusterAnswer, pending: PendingRequest): InstalledAnswer {
  const membership = new Int32Array(pending.capacity).fill(NOT_DRAWN);

  for (let point = 0; point < pending.slots.length; point++) {
    membership[pending.slots[point]!] = answer.membership[point]!;
  }

  return {
    version: pending.version,
    zoom: pending.zoom,
    kind: groupKindAt(pending.zoom),
    rows: answer.rows,
    membership,
    groupSymbols: pending.groupSymbols,
  };
}

// What the drawn side shows under its grouping, in the shape the marker builder reads. Clusters come first,
// then every marker that stands alone, at its drawn position.
export function drawnMarkerSource(
  drawn: DrawnSide,
  grouping: Grouping,
  context: MarkerContext,
  integerZoom: number,
): MarkerSource {
  const markers: GroupedMarker[] = [];

  const single = (slot: number): GroupedMarker => ({
    isCluster: false,
    lat: drawn.lat[slot]!,
    lng: drawn.lng[slot]!,
    entityId: idAt(drawn, slot),
    affiliation: AFFILIATION_NAME[drawn.affiliation[slot]!]!,
    symbol: symbolName(drawn, drawn.symbol[slot]!),
  });

  if (grouping.kind === "none") {
    for (const slot of markerPoints(drawn, context, integerZoom).slots) markers.push(single(slot));

    return { markers, clusterHolding: () => undefined };
  }

  const { rows, membership, kind, groupSymbols } = grouping.answer;

  for (let row = 0; row < rows.length; row++) {
    const code = rows.group[row]!;
    const symbol = kind === "symbol" ? groupSymbols[code] : undefined;
    const affiliation = kind === "affiliation" ? AFFILIATION_NAME[code]! : "unknown";

    markers.push({
      isCluster: true,
      lat: rows.lat[row]!,
      lng: rows.lng[row]!,
      clusterId: rows.clusterId[row]!,
      count: rows.count[row]!,
      clusterKey: kind === "all" ? "all" : (symbol ?? affiliation),
      affiliation,
      symbol,
    });
  }

  for (let slot = 0; slot < membership.length; slot++) {
    if (membership[slot] === SINGLE) markers.push(single(slot));
  }

  return {
    markers,
    clusterHolding: (id) => {
      const slot = slotOf(drawn, id);
      const row = slot === undefined ? undefined : membership[slot];

      return row === undefined || row < 0 ? undefined : markers[row];
    },
  };
}
