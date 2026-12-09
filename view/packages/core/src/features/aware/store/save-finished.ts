import { toast } from "@hydris/ui/lib/sonner";

import { errorMessage } from "../../../lib/api/error-message";
import { pushPath, updateDrawing } from "../../../lib/api/use-entity-mutation";
import { TOOL } from "../utils/map-paths";
import { useEntityStore } from "./entity-store";
import type { Finished } from "./map-mode-store";
import { useMapModeStore } from "./map-mode-store";
import { useSelectionStore } from "./selection-store";

export async function saveFinished(finished: Finished) {
  if (!finished) return;

  if (finished.kind === "edit") {
    const { edit } = finished;
    const entity = useEntityStore.getState().entities.get(edit.entityId);

    if (!entity) return;

    try {
      await updateDrawing(entity, edit.kind, edit.points, edit.rings, edit.radiusM);
    } catch (err) {
      toast.error(errorMessage(err) || "Failed to save changes");
    }

    return;
  }

  const { path } = finished;

  try {
    const entityId = await pushPath(path);

    useMapModeStore.getState().markSaved(path.id, entityId);
    // finishing a shape is the same act as picking one, so its details open without a search for
    // what was just drawn
    useSelectionStore.getState().select(entityId);
  } catch (err) {
    useMapModeStore.getState().removePath(path.id);
    const message = errorMessage(err);

    toast.error(`Failed to save ${TOOL[path.kind].label}${message ? `: ${message}` : ""}`);
  }
}
