import { EntityComponent } from "@projectqai/proto/components";
import { type Entity } from "@projectqai/proto/world";

import { useEntityStore } from "../../store/entity-store";
import { useLiveStreams, useSyncDelay } from "./use-media-subscription";

// the component a subscription names, as the engine's streams say it
function componentNumber(component: string): EntityComponent {
  return component === "image"
    ? EntityComponent.EntityComponentImage
    : EntityComponent.EntityComponentVideoFrame;
}

// A stream's latency as the engine measures it (StreamComponent latency_ms): how long after their
// capture its frames, or the detections citing them, reach the node. null while not known.
function latencyOf(
  entities: Map<string, Entity>,
  entityId: string,
  component: string,
): number | null {
  const n = componentNumber(component);
  const st = entities.get(entityId)?.stream?.streams.find((s) => s.component === n);

  return st?.latencyMs ?? null;
}

// how late a camera's stream is, for its own badge
export function useStreamLatency(entityId: string | null, component: string): number | null {
  return useEntityStore((s) => (entityId ? latencyOf(s.entities, entityId, component) : null));
}

export type SyncStatus = {
  // the delay synced live cameras play at, the server's (capped); null while none plays synced
  delayMs: number | null;
  // the latency of every live camera played now whose latency is known
  latencies: number[];
};

// what the sync switch tells: the node's one delay, and how late each live camera is, from which
// it reads drift and stalls
export function useSyncStatus(): SyncStatus {
  const delayMs = useSyncDelay();
  const keys = useLiveStreams();

  // a string, so that the store's frequent changes re-render only when a latency does
  const joined = useEntityStore((s) =>
    keys
      .split("\n")
      .filter(Boolean)
      .map((k) => {
        const [entityId, component] = k.split("\u0000");

        return latencyOf(s.entities, entityId!, component!);
      })
      .filter((l): l is number => l != null)
      .join(","),
  );

  return { delayMs, latencies: joined ? joined.split(",").map(Number) : [] };
}
