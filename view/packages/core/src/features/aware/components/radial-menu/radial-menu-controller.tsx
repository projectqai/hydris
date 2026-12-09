import { create } from "@bufbuild/protobuf";
import { generateSymbol } from "@hydris/map-engine/utils/symbol-atlas";
import { RadialMenu } from "@hydris/ui/radial-menu";
import { PlanarPointSchema } from "@projectqai/proto/geometry";
import { TaskExecutionTargetSchema } from "@projectqai/proto/tasking";
import type { Entity } from "@projectqai/proto/world";
import { useCallback, useContext, useEffect, useMemo } from "react";
import { Platform } from "react-native";

import { useRunTaskable } from "../../../../lib/api/use-run-task";
import { getEntityName, isDetectionEntity } from "../../../../lib/api/use-track-utils";
import { useEntityDelete } from "../../hooks/use-entity-delete";
import {
  entityTarget,
  useEntityTaskables,
  usePositionTaskables,
} from "../../hooks/use-entity-taskables";
import { PaletteContext } from "../../palette-context";
import { usePlacement } from "../../placement-context";
import { useEntityStore } from "../../store/entity-store";
import { useMapModeStore } from "../../store/map-mode-store";
import { moveDrawing } from "../../store/move-drawing";
import { useRadialMenuStore } from "../../store/radial-menu-store";
import { useSelectionStore } from "../../store/selection-store";
import { isDrawn, readDrawing } from "../../utils/transform-entities";
import { resolvePositionItems, resolveRadialItems } from "./resolve-items";

function deleteTitle(entity: Entity): string {
  if (readDrawing(entity)?.kind === "range") return "Delete R&B";

  if (isDrawn(entity)) return "Delete drawing";

  if (isDetectionEntity(entity)) return "Delete detection";

  return "Delete device";
}

export function RadialMenuController() {
  const open = useRadialMenuStore((s) => s.open);
  const close = useRadialMenuStore((s) => s.close);
  const entity = open?.entity ?? null;
  const entityGone = useEntityStore((s) => entity !== null && !s.entities.has(entity.id));
  const entityTaskables = useEntityTaskables(entity?.id);
  const positionTaskables = usePositionTaskables();
  const palette = useContext(PaletteContext);
  const placement = usePlacement();
  const { run: runTaskable } = useRunTaskable();
  const { request: requestDelete, dialog: deleteDialog } = useEntityDelete();

  useEffect(() => {
    if (entityGone) close();
  }, [entityGone, close]);

  useEffect(() => {
    if (!open || Platform.OS !== "web") return;

    const closeOnWheel = (e: WheelEvent) => {
      e.preventDefault();
      close();
    };

    window.addEventListener("wheel", closeOnWheel, { passive: false });

    return () => window.removeEventListener("wheel", closeOnWheel);
  }, [open, close]);

  // Suppress native menu and dismiss radial.
  useEffect(() => {
    if (!open || Platform.OS !== "web") return;
    const handleContext = (e: MouseEvent) => {
      e.preventDefault();
      close();
    };
    window.addEventListener("contextmenu", handleContext);
    return () => window.removeEventListener("contextmenu", handleContext);
  }, [open, close]);

  const handleSelect = useCallback(
    async (id: string) => {
      if (id.startsWith("task:")) {
        const taskId = id.slice("task:".length);
        const taskable = entityTaskables.find((t) => t.id === taskId);
        const target = entity
          ? taskable && entityTarget(taskable, entity.id)
          : open
            ? create(TaskExecutionTargetSchema, {
                kind: {
                  case: "position",
                  value: create(PlanarPointSchema, {
                    latitude: open.lat,
                    longitude: open.lng,
                  }),
                },
              })
            : undefined;

        await runTaskable(taskId, target);
        return;
      }

      // The menu shows the entity as it was on opening. Act on what it is now.
      const current = entity && useEntityStore.getState().entities.get(entity.id);

      if (!current) return;

      if (id === "built-in:follow") useSelectionStore.getState().toggleFollow();
      if (id === "built-in:configure") palette.open({ kind: "config", entityId: current.id });
      if (id === "built-in:reposition") placement.enterPlacement(current, { recenter: true });
      if (id === "built-in:move") moveDrawing(current, placement.enterPlacement);
      if (id === "built-in:edit") {
        const shape = readDrawing(current);

        if (shape) useMapModeStore.getState().enter({ kind: "edit", entityId: current.id, shape });
      }
      if (id === "built-in:delete") requestDelete(current, deleteTitle(current));
    },
    [entity, entityTaskables, open, runTaskable, palette, placement, requestDelete],
  );

  const items = useMemo(
    () =>
      entity
        ? resolveRadialItems(entity, entityTaskables, placement.canPlace)
        : resolvePositionItems(positionTaskables),
    [entity, entityTaskables, positionTaskables, placement.canPlace],
  );

  useEffect(() => {
    if (open && items.length === 0) close();
  }, [open, items.length, close]);

  const sidc = entity?.symbol?.milStd2525C;
  const title = entity ? getEntityName(entity) : "Map position";

  return (
    <>
      {open && items.length > 0 && (
        <RadialMenu
          position={{ x: open.x, y: open.y }}
          items={items}
          title={title}
          titleIconUri={sidc ? generateSymbol(sidc) : undefined}
          onSelect={handleSelect}
          onClose={close}
        />
      )}
      {deleteDialog}
    </>
  );
}
