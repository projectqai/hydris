import { create as createProto } from "@bufbuild/protobuf";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import {
  ConfigurationComponentSchema,
  EntitySchema,
  LifetimeSchema,
} from "@projectqai/proto/world";
import { create } from "zustand";

import { nextConfigVersion } from "../../../lib/api/use-entity-mutation";
import { worldClient } from "../../../lib/api/world-client";
import { EXPERIMENTAL_SERVICE } from "./entity-filters";
import { getLiveEntity, useEntityStore } from "./entity-store";

const useExperimentalStore = create(() => ({ enabled: false }));

// A new stream empties the entity store until its snapshot comes, so the switch keeps the last value
// the engine sent instead of reading as off in between.
useEntityStore.subscribe(() => {
  const entity = getLiveEntity(EXPERIMENTAL_SERVICE);

  if (!entity) return;

  const enabled = entity.config?.value?.enabled === true;

  if (enabled !== useExperimentalStore.getState().enabled) {
    useExperimentalStore.setState({ enabled });
  }
});

export function useExperimental(): boolean {
  return useExperimentalStore((state) => state.enabled);
}

export async function setExperimental(enabled: boolean): Promise<void> {
  const version = nextConfigVersion(getLiveEntity(EXPERIMENTAL_SERVICE));

  const response = await worldClient.push({
    changes: [
      createProto(EntitySchema, {
        id: EXPERIMENTAL_SERVICE,
        config: createProto(ConfigurationComponentSchema, { value: { enabled }, version }),
        lifetime: createProto(LifetimeSchema, { from: timestampNow() }),
      }),
    ],
  });

  if (!response.accepted) throw new Error(response.debug || "The engine refused the switch");
}
