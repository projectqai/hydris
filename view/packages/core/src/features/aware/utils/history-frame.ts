import { equals } from "@bufbuild/protobuf";
import type { Timestamp } from "@bufbuild/protobuf/wkt";
import { type Entity, EntitySchema } from "@projectqai/proto/world";

/** What a history source delivers for one instant, relative to the world shown before it. */
export type HistoryFrame = {
  /** the instant the engine served (a snapshot's at, clamped to the recorded range) */
  servedAt: number;
  /** newest version of each entity that differs from what is shown */
  updated: Entity[];
  /** ids shown now that are not in the world at servedAt */
  left: string[];
};

const sameTimestamp = (a: Timestamp | undefined, b: Timestamp | undefined) =>
  a?.seconds === b?.seconds && a?.nanos === b?.nanos;

// fresh alone does not mark a version: a component expiring changes an entity without a new fresh
function sameVersion(a: Entity, b: Entity) {
  return sameTimestamp(a.lifetime?.fresh, b.lifetime?.fresh) && equals(EntitySchema, a, b);
}

/** The frame that turns the shown world into a recorded one, keeping every entity that did not change. */
export function diffHistory(
  shown: ReadonlyMap<string, Entity>,
  recorded: readonly Entity[],
  servedAt: number,
): HistoryFrame {
  const updated: Entity[] = [];
  const present = new Set<string>();

  for (const entity of recorded) {
    present.add(entity.id);
    const current = shown.get(entity.id);

    if (!current || !sameVersion(current, entity)) updated.push(entity);
  }

  const left: string[] = [];

  for (const id of shown.keys()) {
    if (!present.has(id)) left.push(id);
  }

  return { servedAt, updated, left };
}
