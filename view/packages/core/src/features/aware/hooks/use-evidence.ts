import type { Entity } from "@projectqai/proto/world";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useShallow } from "zustand/react/shallow";

import { useEntityStore } from "../store/entity-store";

const EMPTY_EVIDENCE: string[] = [];

export type EvidenceEntry =
  | { id: string; status: "resolved"; entity: Entity }
  | { id: string; status: "loading" }
  | { id: string; status: "notRecorded" }
  | { id: string; status: "failed"; retrying: boolean };

function withId(ids: Set<string>, id: string) {
  return ids.has(id) ? ids : new Set(ids).add(id);
}

function clearRecoveredFailures(failedIds: Set<string>, recovered: string[]) {
  const next = new Set(failedIds);

  for (const id of recovered) next.delete(id);

  return next;
}

// Resolves only the first `shown` ids, as a detection may cite thousands. `total` counts them all.
export function useEvidence(entity: Entity, shown = Number.POSITIVE_INFINITY) {
  const detectionEvidence = entity.detection?.evidence ?? EMPTY_EVIDENCE;
  const trackEvidence = entity.track?.evidence ?? EMPTY_EVIDENCE;

  const citedIds = useMemo(() => {
    if (trackEvidence.length === 0) return detectionEvidence;

    if (detectionEvidence.length === 0) return trackEvidence;

    return [...new Set([...detectionEvidence, ...trackEvidence])];
  }, [detectionEvidence, trackEvidence]);

  // an entity that carries an artifact does not count as evidence of itself
  const ownId = entity.artifact ? entity.id : null;

  const allIds = useMemo(
    () => (ownId === null ? citedIds : citedIds.filter((id) => id !== ownId)),
    [citedIds, ownId],
  );

  const evidenceIds = useMemo(
    () => (allIds.length > shown ? allIds.slice(0, shown) : allIds),
    [allIds, shown],
  );

  const inFlightIds = useRef(new Set<string>());
  const [failedIds, setFailedIds] = useState<Set<string>>(() => new Set());
  const [retryingIds, setRetryingIds] = useState<Set<string>>(() => new Set());
  const [notRecordedIds, setNotRecordedIds] = useState<Set<string>>(() => new Set());
  const rewound = useEntityStore((s) => s.historyAt !== null);
  const fetchEntity = useEntityStore((s) => s.fetchEntity);

  const resolvedEntities = useEntityStore(
    useShallow((s) => evidenceIds.map((id) => s.entities.get(id))),
  );

  const loadEntities = useCallback(
    (ids: string[]) => {
      const entities = useEntityStore.getState().entities;
      const pending = ids.filter((id) => !entities.has(id) && !inFlightIds.current.has(id));

      if (pending.length === 0) return;

      for (const id of pending) inFlightIds.current.add(id);

      const markFailed = (id: string) => setFailedIds((current) => withId(current, id));

      for (const id of pending) {
        void fetchEntity(id)
          .then(
            (resolved) => {
              if (!resolved) {
                markFailed(id);

                return;
              }

              // fetched but not shown: the recorded instant lacks it
              if (!useEntityStore.getState().entities.has(id)) {
                setNotRecordedIds((current) => withId(current, id));
              }
            },
            () => markFailed(id),
          )
          .finally(() => {
            inFlightIds.current.delete(id);
            setRetryingIds((current) => {
              if (!current.has(id)) return current;

              const next = new Set(current);
              next.delete(id);

              return next;
            });
          });
      }
    },
    [fetchEntity],
  );

  useEffect(() => {
    const recovered = evidenceIds.filter(
      (id, index) => failedIds.has(id) && resolvedEntities[index],
    );

    if (recovered.length > 0) {
      setFailedIds((current) => clearRecoveredFailures(current, recovered));
    }

    loadEntities(evidenceIds.filter((id) => !failedIds.has(id)));
  }, [evidenceIds, failedIds, loadEntities, resolvedEntities]);

  // The failed entry stays shown while it retries, so the row keeps its content and size.
  const retry = useCallback(
    (id: string) => {
      setRetryingIds((current) => new Set(current).add(id));
      loadEntities([id]);
    },
    [loadEntities],
  );

  const entries = evidenceIds.map<EvidenceEntry>((id, index) => {
    const resolved = resolvedEntities[index];

    if (resolved) return { id, status: "resolved", entity: resolved };

    if (rewound && notRecordedIds.has(id)) return { id, status: "notRecorded" };

    if (failedIds.has(id)) return { id, status: "failed", retrying: retryingIds.has(id) };

    return { id, status: "loading" };
  });

  return { entries, total: allIds.length, retry };
}
