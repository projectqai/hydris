import type { MapViewState, WireDelta } from "@hydris/map-engine/engine/map-delta";

import { useEntityStore } from "../store/entity-store";
import { createMapPusher, type MapPusher } from "./map-pusher";
import { chunkDelta, createDeltaBuilder } from "./transform-entities";

export const BRIDGE_CHUNK_SIZE = 5000;

export type StoreMapPusher = MapPusher & {
  setView: (view: MapViewState) => void;
  rebuild: (failedSeq: number) => void;
};

// Subscribed outside render, since a pane re-render resends every map prop over the webview bridge. It sends
// nothing until the caller first reports a change, so the caller already holds it when the map answers.
export function createStoreMapPusher(
  send: (delta: WireDelta, seq: number) => void,
  view: MapViewState,
): StoreMapPusher {
  const deltas = createDeltaBuilder(view);

  const pusher = createMapPusher({
    send,
    build: () => {
      const { entities, detectionEntityIds } = useEntityStore.getState();
      const delta = deltas.build(entities, detectionEntityIds);

      return chunkDelta(delta, BRIDGE_CHUNK_SIZE);
    },
  });

  const unsubscribe = useEntityStore.subscribe((state, prev) => {
    const change = state.lastChange;

    if (change === prev.lastChange) return;

    deltas.accumulate(change);
    pusher.changed();
  });

  return {
    ...pusher,
    setView: (next) => {
      deltas.setView(next);
      pusher.changed();
    },
    rebuild: (failedSeq) => {
      deltas.rebuild();
      pusher.changed();
      pusher.drawn(failedSeq);
    },
    stop: () => {
      unsubscribe();
      pusher.stop();
    },
  };
}
