import { EntityComponent } from "@projectqai/proto/components";

import { ASSET_COMPONENTS } from "../../../lib/api/use-track-utils";

/** The engine's switch for its experimental mode; only an admin connection may write it. */
export const EXPERIMENTAL_SERVICE = "experimental.service";

export const LANE_FILTER = {
  or: [
    { component: [EntityComponent.EntityComponentDetection] },
    { component: [EntityComponent.EntityComponentTrack] },
    { component: ASSET_COMPONENTS },
  ],
};

/**
 * Component filter for listEntities and watchEntities. With it the engine emits Unobserved when a
 * required component disappears before lifetime.until (per-component GC).
 */
export const ENTITY_STREAM_FILTER = {
  or: [
    // tracks, assets, sensors
    { component: [EntityComponent.EntityComponentGeo] },
    ...LANE_FILTER.or,
    // config tree
    { component: [EntityComponent.EntityComponentDevice] },
    // orphaned configs (no device component)
    { component: [EntityComponent.EntityComponentConfigurable] },
    // coverage, history, prediction, drawn ranges
    { component: [EntityComponent.EntityComponentShape] },
    // action buttons
    { component: [EntityComponent.EntityComponentTaskable] },
    // runs that are separate entities
    { component: [EntityComponent.EntityComponentTaskExecution] },
    // plugin map overlays
    { component: [EntityComponent.EntityComponentMapLayer] },
    // carries only a config, so no component above matches it
    { id: EXPERIMENTAL_SERVICE },
  ],
};

// A snapshot shows what the live stream shows, plus artifacts. Live, artifacts are fetched on
// demand. A historic one may have expired since, so it comes with the snapshot (nothing draws it),
// and the history serves its file.
export const HISTORY_FILTER = {
  or: [...ENTITY_STREAM_FILTER.or, { component: [EntityComponent.EntityComponentArtifact] }],
};
