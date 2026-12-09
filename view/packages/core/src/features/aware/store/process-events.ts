import { isFieldSet } from "@bufbuild/protobuf";
import { reflect } from "@bufbuild/protobuf/reflect";
import type { Entity } from "@projectqai/proto/world";
import { EntityChange, EntitySchema } from "@projectqai/proto/world";

type Intake = "whole" | "diff" | "delete" | null;

function intakeOf(t: EntityChange): Intake {
  switch (t) {
    case EntityChange.EntityChangeReplaced:
      return "whole";
    case EntityChange.EntityChangeUpdated:
      return "diff";
    case EntityChange.EntityChangeExpired:
    case EntityChange.EntityChangeUnobserved:
      return "delete";
    default:
      return null;
  }
}

/** The held entity with each component the diff carries replacing the held one. */
export function mergeDiff(held: Entity, diff: Entity): Entity {
  const merged = { ...held };
  const target = reflect(EntitySchema, merged);
  const sent = reflect(EntitySchema, diff);

  for (const field of EntitySchema.fields) {
    if (isFieldSet(diff, field)) target.set(field, sent.get(field));
  }

  return merged;
}

/**
 * Classify a stream event into pendingUpdates or pendingDeletes.
 * Mutates both maps in place; an entity is never left in both. A pending update is always the
 * whole entity. A diff merges onto the pending one, else onto the live world's.
 */
export function classifyEvent(
  event: { entity?: Entity; t: EntityChange },
  pendingUpdates: Map<string, Entity>,
  pendingDeletes: Set<string>,
  live: ReadonlyMap<string, Entity>,
  refetch: (id: string) => void,
): void {
  const { entity, t } = event;

  if (!entity?.id) return;

  const intake = intakeOf(t);

  if (intake === "whole") {
    pendingDeletes.delete(entity.id);
    pendingUpdates.set(entity.id, entity);
  } else if (intake === "diff") {
    const held = pendingUpdates.get(entity.id) ?? live.get(entity.id);

    // Unreachable while the engine diffs only after a Replaced. Storing the diff would hold a partial.
    if (held) pendingUpdates.set(entity.id, mergeDiff(held, entity));
    else refetch(entity.id);
  } else if (intake === "delete") {
    pendingUpdates.delete(entity.id);
    pendingDeletes.add(entity.id);
  }
}
