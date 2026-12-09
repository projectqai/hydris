import { type Timestamp, timestampMs } from "@bufbuild/protobuf/wkt";
import type { TimeWindow } from "@hydris/ui/lib/time-window";
import type { HistoryInterval, HistoryLane, HistoryLanesResponse } from "@projectqai/proto/history";
import type { ClassificationIdentity } from "@projectqai/proto/world";

export type Interval = [start: number, end: number];

export type Lane = {
  identity: ClassificationIdentity;
  alive: Interval[];
  current: Interval[];
};

export type LaneEntity = Lane & { id: string; label: string };

export type TaxonomyLane = Lane & { taxonomy: string; entities: LaneEntity[] };

export type DetectorLane = LaneEntity & { taxonomies: TaxonomyLane[] };

/** A row of the timeline: a detector, or an entity that no detector produced and that is none. */
export type LaneRow = ({ kind: "entity" } & LaneEntity) | ({ kind: "detector" } & DetectorLane);

/** How many lanes the engine sent, of how many there are, when it left some out. */
export type LanesCapped = { sent: number; total: number };

export type LanesAnswered = TimeWindow & {
  follows: boolean;
  answeredAt: number;
};

/** A press on a taxonomy row: which of its entities was newest at `at` is the engine's to say. */
export type TaxonomyPick = { detectorId: string; taxonomy: string; at: number };

type CutSpan = { spanEnd: number; drawUntil: number };

const ms = (t?: Timestamp) => (t ? timestampMs(t) : 0);

const intervals = (sent: HistoryInterval[], cut: CutSpan | null = null): Interval[] =>
  sent.map((i) => {
    const end = ms(i.until);

    return [ms(i.from), cut && end >= cut.spanEnd ? cut.drawUntil : end];
  });

const lane = (sent: HistoryLane, cut: CutSpan | null): Lane => ({
  identity: sent.identity,
  alive: intervals(sent.alive, cut),
  current: intervals(sent.current, cut),
});

const entityLane = (sent: HistoryLane, cut: CutSpan | null): LaneEntity => ({
  id: sent.entityId,
  label: sent.label,
  ...lane(sent, cut),
});

export function laneRows(res: HistoryLanesResponse, cut: CutSpan | null): LaneRow[] {
  // a detector's lane always has one lane per taxonomy under it, an entity's has none
  return res.lanes.map((sent): LaneRow => {
    if (sent.children.length === 0) return { kind: "entity", ...entityLane(sent, cut) };

    const taxonomies = sent.children.map((taxonomy) => ({
      taxonomy: taxonomy.taxonomy,
      ...lane(taxonomy, cut),
      entities: taxonomy.children.map((entity) => entityLane(entity, cut)),
    }));

    return { kind: "detector", ...entityLane(sent, cut), taxonomies };
  });
}

/**
 * The entity of the picked taxonomy alive at its instant that appeared last. The answer clips every
 * interval to the span asked, so first seen, sent unclipped, tells them apart.
 */
export function newestAliveIn(res: HistoryLanesResponse, pick: TaxonomyPick): string | null {
  const taxonomy = res.lanes
    .find((sent) => sent.entityId === pick.detectorId)
    ?.children.find((sent) => sent.taxonomy === pick.taxonomy);

  let newest: { id: string; seen: number; start: number } | null = null;

  for (const sent of taxonomy?.children ?? []) {
    const alive = intervals(sent.alive).find(([start, end]) => start <= pick.at && pick.at <= end);

    if (!alive) continue;

    const seen = ms(sent.firstSeen);

    if (!newest || seen > newest.seen || (seen === newest.seen && alive[0] > newest.start)) {
      newest = { id: sent.entityId, seen, start: alive[0] };
    }
  }

  return newest?.id ?? null;
}

// A late change dated before a window in the past moves the state it starts from but none of its
// bars, so such a window is asked again this often all the same.
const PAST_LANES_MS = 30_000;

export function lanesOutdated(
  asked: TimeWindow & { follows: boolean },
  answered: LanesAnswered | null,
  barsChanged: boolean,
  now: number,
) {
  return (
    asked.follows ||
    barsChanged ||
    answered?.from !== asked.from ||
    answered.to !== asked.to ||
    now - answered.answeredAt >= PAST_LANES_MS
  );
}

export const rowsIn = (rows: readonly LaneRow[], from: number, to: number) =>
  rows.filter(({ alive }) => alive.some(([start, end]) => end >= from && start <= to));
