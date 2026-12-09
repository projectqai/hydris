import type { Affiliation, EntityData, EntityFilter } from "../types";

export type ShapeVisibilityContext = {
  coverageShapeIds: Set<string>;
  assemblyOutlineIds: Set<string>;
  visibleAssemblyOutlineIds: Set<string>;
  trackShapeIds: Set<string>;
  filter: EntityFilter;
  selectedId: string | null;
  selectedTrackShapeIds: Set<string>;
  entities: Pick<ReadonlyMap<string, EntityData>, "get">;
  detectionsVisible: boolean;
  trackHistoryVisible: boolean;
  shapesVisible: boolean;
};

export function isHiddenDetection(
  entity: Pick<EntityData, "id" | "shape" | "isDetection">,
  detectionsVisible: boolean,
  selectedId: string | null,
): boolean {
  return !!entity.shape && !!entity.isDetection && !detectionsVisible && entity.id !== selectedId;
}

export function isShapeVisible(
  shapeId: string,
  affiliation: Affiliation,
  ctx: ShapeVisibilityContext,
): boolean {
  if (ctx.coverageShapeIds.has(shapeId)) return false;
  // an outline follows its root's visibility, not the shape toggles
  if (ctx.assemblyOutlineIds.has(shapeId)) return ctx.visibleAssemblyOutlineIds.has(shapeId);
  if (!ctx.filter.tracks[affiliation]) return false;

  const entity = ctx.entities.get(shapeId);

  if (entity && isHiddenDetection(entity, ctx.detectionsVisible, ctx.selectedId)) return false;

  if (shapeId === ctx.selectedId || entity?.isDetection) return true;
  if (ctx.trackShapeIds.has(shapeId)) {
    return ctx.trackHistoryVisible || ctx.selectedTrackShapeIds.has(shapeId);
  }
  return ctx.shapesVisible;
}
