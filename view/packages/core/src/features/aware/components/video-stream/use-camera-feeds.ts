import type { Entity } from "@projectqai/proto/world";
import { useShallow } from "zustand/react/shallow";

import { selectChildEntities, useEntityStore } from "../../store/entity-store";
import { type CameraFeed, getCameraFeeds } from "./camera-feeds";

export function useCameraFeeds(camera: Entity | undefined): CameraFeed[] {
  const children = useEntityStore(useShallow(selectChildEntities(camera?.id)));

  return getCameraFeeds(camera, children);
}
