import type { Entity, GeoSpatialComponent } from "@projectqai/proto/world";
import { DeviceState, SortField } from "@projectqai/proto/world";
import { create } from "zustand";

import {
  getBattleDimensionRank,
  getEntityName,
  isAsset,
  isDetectionEntity,
  isTrack,
  timestampToMs,
} from "../../../lib/api/use-track-utils";
import { worldClient } from "../../../lib/api/world-client";
import { createBackoff } from "../../../lib/backoff";
import { startStreamDeadline } from "../../../lib/stream-deadline";
import { readinessSeverity } from "../utils/asset-readiness";
import type { HistoryFrame } from "../utils/history-frame";
import type { ChangeSet } from "../utils/transform-entities";
import { ENTITY_STREAM_FILTER } from "./entity-filters";
import type { ListSortField, SortConfig } from "./left-panel-store";
import { useLeftPanelStore } from "./left-panel-store";
import { classifyEvent } from "./process-events";
import { useSelectionStore } from "./selection-store";

const DERIVED_STATE_INTERVAL_MS = 500;

/** The recorder's service entity: its metrics are the recorder's state. */
export const RECORDER_SERVICE = "recorder.service";

let abortController: AbortController | null = null;
let reconnectTimeout: ReturnType<typeof setTimeout> | null = null;

let flushRequest:
  | { kind: "frame"; handle: number }
  | { kind: "timer"; handle: ReturnType<typeof setTimeout> }
  | null = null;

let derivedStateTimeout: ReturnType<typeof setTimeout> | null = null;

function cancelScheduledFlush() {
  if (flushRequest?.kind === "frame") cancelAnimationFrame(flushRequest.handle);

  if (flushRequest?.kind === "timer") clearTimeout(flushRequest.handle);

  flushRequest = null;
}

// a hidden browser tab runs no frames, so it flushes on a timer to keep live changes and alarms arriving
const HIDDEN_FLUSH_MS = 250;

const pageHidden = () => typeof document !== "undefined" && document.visibilityState === "hidden";

// a frame that was due when the tab hid would wait until the tab is shown again
if (typeof document !== "undefined") {
  document.addEventListener("visibilitychange", () => {
    if (flushRequest?.kind !== "frame" || !pageHidden()) return;

    cancelScheduledFlush();
    scheduleFlush();
  });
}

// positions of the shown world, so its changes can tell the map whether anything moved
const previousPositions = new Map<string, { lat: number; lng: number }>();
let changeVersion = 0;
const pendingFetches = new Map<string, object>();

const pendingUpdates = new Map<string, Entity>();
const pendingDeletes = new Set<string>();

type World = { entities: Map<string, Entity>; detectionEntityIds: Set<string> };

// While a recorded instant is shown, the live stream writes here and the shown world holds the
// recording. Back to live misses nothing.
type LiveShadow = World & {
  deletedWhileRewound: Set<string>;
  // A reconnect emptied it, and a snapshot has no end marker. An id missing at back to live may be
  // one the snapshot has not sent yet.
  cleared: boolean;
};

let shadow: LiveShadow | null = null;
let pendingFrame: HistoryFrame | null = null;
let pendingShown: (() => void)[] = [];

// Undrawn live entities (evidence artifacts) fetched while history is shown. Every frame keeps them
// until live again, because lookups like evidence need them.
const fetchedIntoHistory = new Set<string>();

// each write to the entity map gets the next version, so a consumer can tell when it missed one
function nextChange(
  change: Omit<ChangeSet, "version" | "leftIds"> & Partial<Pick<ChangeSet, "leftIds">>,
): ChangeSet {
  return { leftIds: new Set(), ...change, version: ++changeVersion };
}

function clearedChange(deletedIds = new Set<string>()): ChangeSet {
  return nextChange({ updatedIds: new Set(), deletedIds, geoChanged: true, fullClear: true });
}

export type LiveChange = { version: number; updatedIds: Set<string>; deletedIds: Set<string> };

let liveChangeVersion = 0;

function nextLiveChange(updatedIds: Set<string>, deletedIds = new Set<string>()): LiveChange {
  return { version: ++liveChangeVersion, updatedIds, deletedIds };
}

function cancelDerivedStateUpdate() {
  if (derivedStateTimeout) {
    clearTimeout(derivedStateTimeout);
    derivedStateTimeout = null;
  }
}

// Every stream opens with a full snapshot. Entities the engine deleted while no stream was open (a
// drop, or the app hidden) never get a delete, so the store starts empty instead.
function clearBeforeSnapshot() {
  // while history is shown, only the live world refills
  if (shadow) {
    shadow.entities.clear();
    shadow.detectionEntityIds.clear();
    shadow.cleared = true;
    useEntityStore.setState({ liveChange: nextLiveChange(new Set()) });

    return;
  }

  const state = useEntityStore.getState();

  // an empty store may still owe the lists an update for its last deletes
  if (state.entities.size === 0) return;

  cancelDerivedStateUpdate();
  state.entities.clear();
  state.detectionEntityIds.clear();
  previousPositions.clear();

  useEntityStore.setState({
    lastChange: clearedChange(),
    liveChange: nextLiveChange(new Set()),
    tracks: [],
    assets: [],
    detections: [],
  });
}

export function getLiveEntities(): ReadonlyMap<string, Entity> {
  return shadow?.entities ?? useEntityStore.getState().entities;
}

export function getLiveEntity(id: string): Entity | undefined {
  return getLiveEntities().get(id);
}

export function useLiveEntity(id: string): Entity | undefined {
  return useEntityStore(() => getLiveEntity(id));
}

// while rewound, an entity other than the live world's own object is the recording's, or older
export function assertLive(entity: Entity) {
  if (!shadow || shadow.entities.get(entity.id) === entity) return;

  throw new Error(
    `${getEntityName(entity)} is shown as it was recorded. Go back to live to change it.`,
  );
}

export class NotShowingLiveError extends Error {
  constructor() {
    super("Go live to edit");
  }
}

// while a recorded instant is shown, an operator write could carry the recording's values
export function assertShowingLive() {
  if (useEntityStore.getState().historyAt !== null) throw new NotShowingLiveError();
}

function trackPosition(id: string, geo: Entity["geo"]) {
  if (geo) {
    previousPositions.set(id, { lat: geo.latitude, lng: geo.longitude });
  }
}

function hasGeoMoved(id: string, geo: Entity["geo"]): boolean {
  if (!geo) return false;

  const prev = previousPositions.get(id);

  return !prev || prev.lat !== geo.latitude || prev.lng !== geo.longitude;
}

function put(world: World, entity: Entity) {
  world.entities.set(entity.id, entity);

  if (isDetectionEntity(entity)) {
    world.detectionEntityIds.add(entity.id);
  } else {
    world.detectionEntityIds.delete(entity.id);
  }
}

function remove(world: World, id: string) {
  world.entities.delete(id);
  world.detectionEntityIds.delete(id);
}

/** Puts an entity in the shown world; true when that moves it on the map. */
function show(shown: World, entity: Entity): boolean {
  const moved = hasGeoMoved(entity.id, entity.geo);

  put(shown, entity);
  trackPosition(entity.id, entity.geo);

  return moved;
}

function hide(shown: World, id: string) {
  remove(shown, id);
  previousPositions.delete(id);
}

const EMPTY_CHANGE: ChangeSet = {
  version: 0,
  updatedIds: new Set(),
  deletedIds: new Set(),
  leftIds: new Set(),
  geoChanged: false,
};

type EntityState = {
  entities: Map<string, Entity>;
  detectionEntityIds: Set<string>;
  tracks: Entity[];
  assets: Entity[];
  detections: Entity[];
  selfGeo: GeoSpatialComponent | null;
  hydrisVersion: string | null;
  hydrisUpdateAvailable: string | null;
  stream: StreamStatus;
  lastChange: ChangeSet;
  liveChange: LiveChange;
  /** the instant the engine served for the shown history frame (ms); null when live */
  historyAt: number | null;
};

// error is the last failure. It stays until an event arrives, so retries and a restart after it
// still read as disconnected.
export type StreamStatus =
  | { kind: "stopped"; error: Error | null }
  | { kind: "connecting"; error: Error | null }
  | { kind: "connected" }
  | { kind: "retrying"; error: Error };

const STOPPED: StreamStatus = { kind: "stopped", error: null };

const lastError = (status: StreamStatus) => (status.kind === "connected" ? null : status.error);

export const selectIsConnected = (state: EntityState) => state.stream.kind === "connected";

export const selectStreamError = (state: EntityState) => lastError(state.stream);

type EntityActions = {
  startStream: () => void;
  stopStream: () => void;
  updateEntity: (id: string, updates: Partial<Entity>) => void;
  fetchEntity: (id: string) => Promise<Entity | null>;
  resortEntities: () => void;
  reset: () => void;
  /**
   * Shows a recorded instant from the next frame on; a newer frame replaces one not shown yet.
   * `shown` runs once this frame or a newer one is shown, and not at all if the app goes live first.
   */
  applyHistory: (frame: HistoryFrame, shown?: () => void) => void;
  resumeLive: () => void;
};

export const selectEntity = (id: string | null) => (state: EntityState) =>
  id ? state.entities.get(id) : undefined;

export const selectTracks = (state: EntityState) => state.tracks;
export const selectAssets = (state: EntityState) => state.assets;
export const selectDetections = (state: EntityState) => state.detections;
export const selectSelfGeo = (state: EntityState) => state.selfGeo;

// the child entities of a device (DeviceComponent.parent), e.g. a camera's stream entities
export const selectChildEntities = (parentId: string | undefined) => (state: EntityState) => {
  const result: Entity[] = [];

  if (!parentId) return result;

  for (const entity of state.entities.values()) {
    if (entity.device?.parent === parentId) result.push(entity);
  }

  return result;
};

export const selectDetectionsByDetector = (detectorEntityId: string) => (state: EntityState) => {
  const result: Entity[] = [];

  for (const id of state.detectionEntityIds) {
    const entity = state.entities.get(id);

    if (entity?.detection?.detectorEntityId === detectorEntityId) result.push(entity);
  }

  return result;
};

function entitySortComparator(sort: SortConfig) {
  const dir = sort.descending ? -1 : 1;

  return (a: Entity, b: Entity) => {
    const fieldComparison = compareByField(a, b, sort.field);

    if (fieldComparison !== 0) return fieldComparison * dir;

    if (sort.field === SortField.SortFieldLabel) return 0;

    return compareNames(a, b) * dir;
  };
}

function compareNames(a: Entity, b: Entity): number {
  const nameA = getEntityName(a);
  const nameB = getEntityName(b);

  if (nameA < nameB) return -1;

  return nameA > nameB ? 1 : 0;
}

// higher is worse
const DEVICE_STATE_SEVERITY: Record<DeviceState, number> = {
  [DeviceState.DeviceStateActive]: 0,
  [DeviceState.DeviceStatePending]: 1,
  [DeviceState.DeviceStateDegraded]: 2,
  [DeviceState.DeviceStateFailed]: 3,
};

function deviceSeverity(state: DeviceState | undefined): number {
  return state === undefined ? -1 : DEVICE_STATE_SEVERITY[state];
}

function compareByField(a: Entity, b: Entity, field: ListSortField): number {
  switch (field) {
    case SortField.SortFieldLabel:
      return compareNames(a, b);
    case SortField.SortFieldPriority:
      return (a.priority ?? 0) - (b.priority ?? 0);
    case SortField.SortFieldLifetimeFrom:
      return timestampToMs(a.lifetime?.from) - timestampToMs(b.lifetime?.from);
    case SortField.SortFieldLifetimeUntil:
      return timestampToMs(a.lifetime?.until) - timestampToMs(b.lifetime?.until);
    case SortField.SortFieldLifetimeFresh:
      return timestampToMs(a.lifetime?.fresh) - timestampToMs(b.lifetime?.fresh);
    case SortField.SortFieldGeoAltitude:
      return compareNullableNumbers(a.geo?.altitude, b.geo?.altitude);
    case SortField.SortFieldGeoLatitude:
      return compareNullableNumbers(a.geo?.latitude, b.geo?.latitude);
    case SortField.SortFieldGeoLongitude:
      return compareNullableNumbers(a.geo?.longitude, b.geo?.longitude);
    case SortField.SortFieldClassificationIdentity:
      return (a.classification?.identity ?? 0) - (b.classification?.identity ?? 0);
    case SortField.SortFieldClassificationDimension:
      return getBattleDimensionRank(a) - getBattleDimensionRank(b);
    case SortField.SortFieldBearingAzimuth:
      return compareNullableNumbers(a.bearing?.azimuth, b.bearing?.azimuth);
    case SortField.SortFieldBearingElevation:
      return compareNullableNumbers(a.bearing?.elevation, b.bearing?.elevation);
    case SortField.SortFieldLinkLastSeen:
      return timestampToMs(a.link?.lastSeen) - timestampToMs(b.link?.lastSeen);
    case SortField.SortFieldLinkQuality:
      return compareNullableNumbers(a.link?.linkQualityPercent, b.link?.linkQualityPercent);
    case SortField.SortFieldPowerBatteryCharge:
      return compareNullableNumbers(
        a.power?.batteryChargeRemaining,
        b.power?.batteryChargeRemaining,
      );
    case SortField.SortFieldDeviceState:
      return deviceSeverity(a.device?.state) - deviceSeverity(b.device?.state);
    case "readiness":
      return readinessSeverity(a) - readinessSeverity(b);
    default:
      return 0;
  }
}

export function hasSortValue(entity: Entity, field: ListSortField): boolean {
  switch (field) {
    case SortField.SortFieldLabel:
      return true;
    case SortField.SortFieldPriority:
      return entity.priority != null;
    case SortField.SortFieldLifetimeFrom:
      return entity.lifetime?.from != null;
    case SortField.SortFieldLifetimeFresh:
      return entity.lifetime?.fresh != null;
    case SortField.SortFieldGeoAltitude:
      return entity.geo?.altitude != null;
    case SortField.SortFieldClassificationIdentity:
      return entity.classification?.identity != null;
    case SortField.SortFieldClassificationDimension:
      return getBattleDimensionRank(entity) !== 0;
    case SortField.SortFieldBearingAzimuth:
      return entity.bearing?.azimuth != null;
    case SortField.SortFieldLinkLastSeen:
      return entity.link?.lastSeen != null;
    case SortField.SortFieldLinkQuality:
      return entity.link?.linkQualityPercent != null;
    case SortField.SortFieldPowerBatteryCharge:
      return entity.power?.batteryChargeRemaining != null;
    case "readiness":
      return isAsset(entity);
    case SortField.SortFieldDeviceState:
      return entity.device?.state != null;
    default:
      return false;
  }
}

function compareNullableNumbers(
  a: number | undefined | null,
  b: number | undefined | null,
): number {
  if (a == null && b == null) return 0;

  if (a == null) return 1;

  if (b == null) return -1;

  return a - b;
}

function computeDerivedState(entities: Map<string, Entity>, sort: SortConfig) {
  const tracks: Entity[] = [];
  const assets: Entity[] = [];
  const detections: Entity[] = [];

  for (const entity of entities.values()) {
    if (isDetectionEntity(entity)) {
      detections.push(entity);
    }

    if (isTrack(entity)) {
      tracks.push(entity);
    } else if (isAsset(entity)) {
      assets.push(entity);
    }
  }

  const comparator = entitySortComparator(sort);

  // readiness is an asset-only sort; sort tracks by name instead so we don't
  // derive readiness for thousands of tracks on every flush.
  const trackComparator =
    sort.field === "readiness"
      ? entitySortComparator({ field: SortField.SortFieldLabel, descending: sort.descending })
      : comparator;

  tracks.sort(trackComparator);
  assets.sort(comparator);
  detections.sort((a, b) => {
    return timestampToMs(b.lifetime?.from) - timestampToMs(a.lifetime?.from);
  });

  return {
    tracks,
    assets,
    detections,
  };
}

function scheduleDerivedStateUpdate() {
  if (derivedStateTimeout) return;
  derivedStateTimeout = setTimeout(() => {
    derivedStateTimeout = null;
    const state = useEntityStore.getState();
    const { sort } = useLeftPanelStore.getState();
    useEntityStore.setState(computeDerivedState(state.entities, sort));
  }, DERIVED_STATE_INTERVAL_MS);
}

// a history frame and back to live swap the shown world in one step: the lists follow with the map
function derivedStateNow(entities: Map<string, Entity>) {
  cancelDerivedStateUpdate();

  return computeDerivedState(entities, useLeftPanelStore.getState().sort);
}

type LiveBatch = { updatedIds: Set<string>; deletedIds: Set<string>; geoChanged: boolean };

function batchChanges(world: World): boolean {
  for (const id of pendingDeletes) {
    if (world.entities.has(id)) return true;
  }

  for (const [id, entity] of pendingUpdates) {
    if (world.entities.get(id) !== entity) return true;
  }

  return false;
}

/** Writes the stream's events since the last flush to the live world; null when they change nothing. */
function applyLiveBatch(shown: World): LiveBatch | null {
  const world = shadow ?? shown;
  const changed = batchChanges(world);
  const updates = [...pendingUpdates.values()];
  const updatedIds = new Set(pendingUpdates.keys());
  const deletedIds = new Set(pendingDeletes);
  let geoChanged = deletedIds.size > 0;

  if (!geoChanged && !shadow)
    geoChanged = updates.some((entity) => hasGeoMoved(entity.id, entity.geo));

  pendingUpdates.clear();
  pendingDeletes.clear();

  if (!changed) return null;

  // only the shown world keeps positions
  const write = shadow ? put : show;
  const drop = shadow ? remove : hide;

  if (deletedIds.size > 1000) {
    const survived = [...world.entities.values()].filter((entity) => !deletedIds.has(entity.id));

    world.entities.clear();
    world.detectionEntityIds.clear();

    if (!shadow) previousPositions.clear();

    for (const entity of survived) write(world, entity);
  } else {
    for (const id of deletedIds) drop(world, id);
  }

  for (const entity of updates) write(world, entity);

  if (shadow) {
    for (const id of deletedIds) shadow.deletedWhileRewound.add(id);

    for (const id of updatedIds) shadow.deletedWhileRewound.delete(id);
  }

  return { updatedIds, deletedIds, geoChanged };
}

function showFrame(shown: World, live: LiveShadow, frame: HistoryFrame): ChangeSet {
  const updatedIds = new Set<string>();
  const leftIds = new Set<string>();
  let geoChanged = false;

  for (const id of frame.left) {
    const fetched = fetchedIntoHistory.has(id) ? live.entities.get(id) : undefined;

    if (fetched) {
      if (shown.entities.get(id) === fetched) continue;

      geoChanged = show(shown, fetched) || geoChanged;
      updatedIds.add(id);
    } else if (shown.entities.has(id)) {
      hide(shown, id);
      leftIds.add(id);
      geoChanged = true;
    }
  }

  for (const entity of frame.updated) {
    geoChanged = show(shown, entity) || geoChanged;
    updatedIds.add(entity.id);
    leftIds.delete(entity.id);
  }

  return nextChange({ updatedIds, deletedIds: new Set(), leftIds, geoChanged });
}

// the live stream and history frames land together, once per flush
function flush() {
  flushRequest = null;

  const frame = pendingFrame;
  const shown = pendingShown;
  pendingFrame = null;
  pendingShown = [];

  if (!frame && pendingUpdates.size === 0 && pendingDeletes.size === 0) return;

  for (const id of pendingUpdates.keys()) pendingFetches.delete(id);

  for (const id of pendingDeletes) pendingFetches.delete(id);

  useEntityStore.setState((state) => {
    const batch = applyLiveBatch(state);
    const next: Partial<EntityState> = {};

    if (batch) {
      next.liveChange = nextLiveChange(batch.updatedIds, batch.deletedIds);

      if (!shadow) next.lastChange = nextChange(batch);
    }

    if (frame && shadow) {
      next.lastChange = showFrame(state, shadow, frame);
      next.historyAt = frame.servedAt;

      return { ...next, ...derivedStateNow(state.entities) };
    }

    if (!next.liveChange && !next.lastChange) return state;

    if (next.lastChange) scheduleDerivedStateUpdate();

    return next;
  });

  for (const done of shown) done();
}

function scheduleFlush() {
  flushRequest ??= pageHidden()
    ? { kind: "timer", handle: setTimeout(flush, HIDDEN_FLUSH_MS) }
    : { kind: "frame", handle: requestAnimationFrame(flush) };
}

// a stream that ends drops the events it sent since the last flush; a history frame still lands
function dropLiveBatch() {
  pendingUpdates.clear();
  pendingDeletes.clear();
}

/** Back to live as one change: ids the stream deleted while rewound are deletes, other missing ids left. */
function showLive(shown: World, live: LiveShadow): ChangeSet {
  const deletedIds = new Set(live.deletedWhileRewound);

  if (live.cleared) {
    shown.entities.clear();
    shown.detectionEntityIds.clear();
    previousPositions.clear();

    for (const entity of live.entities.values()) show(shown, entity);

    // what the reconnect would have reported live
    return clearedChange(deletedIds);
  }

  const updatedIds = new Set<string>();
  const leftIds = new Set<string>();
  let geoChanged = false;

  for (const id of shown.entities.keys()) {
    if (live.entities.has(id)) continue;

    hide(shown, id);
    geoChanged = true;

    if (!deletedIds.has(id)) leftIds.add(id);
  }

  for (const [id, entity] of live.entities) {
    if (shown.entities.get(id) === entity) continue;

    geoChanged = show(shown, entity) || geoChanged;
    updatedIds.add(id);
  }

  return nextChange({ updatedIds, deletedIds, leftIds, geoChanged });
}

export const useEntityStore = create<EntityState & EntityActions>()((set, get) => ({
  entities: new Map(),
  detectionEntityIds: new Set(),
  tracks: [],
  assets: [],
  detections: [],
  selfGeo: null,
  hydrisVersion: null,
  hydrisUpdateAvailable: null,
  stream: STOPPED,
  lastChange: EMPTY_CHANGE,
  liveChange: { version: 0, updatedIds: new Set(), deletedIds: new Set() },
  historyAt: null,

  startStream: () => {
    if (abortController) return;

    abortController = new AbortController();
    const controller = abortController;

    const backoff = createBackoff(250, 5000);

    dropLiveBatch();

    function handleStreamError(err: Error) {
      const signal = controller.signal;

      if (signal.aborted) return;

      set({ stream: { kind: "retrying", error: err } });

      const delay = backoff.next();

      if (reconnectTimeout) clearTimeout(reconnectTimeout);
      reconnectTimeout = setTimeout(() => {
        if (signal.aborted) return;

        dropLiveBatch();
        void stream();
      }, delay);
    }

    function fetchHydrisVersion() {
      if (useEntityStore.getState().hydrisVersion) return;
      worldClient.getLocalNode({}).then(
        (res) => {
          const node = res.entity?.device?.node;
          const patch: Partial<EntityState> = {};

          if (node?.hydrisVersion) patch.hydrisVersion = node.hydrisVersion;

          if (node?.hydrisUpdateAvailable) patch.hydrisUpdateAvailable = node.hydrisUpdateAvailable;

          if (res.entity?.geo) patch.selfGeo = res.entity.geo;

          set(patch);
        },
        () => {},
      );
    }

    async function stream() {
      const signal = controller.signal;

      if (signal.aborted) return;

      clearBeforeSnapshot();
      set((state) => ({ stream: { kind: "connecting", error: lastError(state.stream) } }));

      const deadline = startStreamDeadline(signal);

      try {
        const { sort } = useLeftPanelStore.getState();
        // the server sorts only by proto fields, and the client derives "readiness", so the stream
        // orders by label
        const serverField = sort.field === "readiness" ? SortField.SortFieldLabel : sort.field;
        const sortOptions = [{ field: serverField, descending: sort.descending }];

        fetchHydrisVersion();

        let receivedFirst = false;
        let eventsSinceYield = 0;

        for await (const event of worldClient.watchEntities(
          {
            filter: ENTITY_STREAM_FILTER,
            sort: sortOptions,
            behaviour: { maxRateHz: 10000, diff: true },
          },
          { signal: deadline.signal },
        )) {
          if (signal.aborted) break;

          deadline.heard();

          if (!receivedFirst) {
            set({ stream: { kind: "connected" } });
            backoff.reset();
            receivedFirst = true;
          }

          if (event.entity) {
            classifyEvent(
              event,
              pendingUpdates,
              pendingDeletes,
              getLiveEntities(),
              (id) => void get().fetchEntity(id),
            );
            scheduleFlush();
          }

          if (++eventsSinceYield >= 200) {
            eventsSinceYield = 0;
            await new Promise<void>((r) => setTimeout(r, 0));
          }
        }

        handleStreamError(new Error("entity stream ended"));
      } catch (err) {
        handleStreamError(err instanceof Error ? err : new Error(String(err)));
      } finally {
        deadline.stop();
      }
    }

    void stream();
  },

  stopStream: () => {
    abortController?.abort();
    abortController = null;

    if (reconnectTimeout) {
      clearTimeout(reconnectTimeout);
      reconnectTimeout = null;
    }

    dropLiveBatch();
    set((state) => ({ stream: { kind: "stopped", error: lastError(state.stream) } }));
  },

  updateEntity: (id, updates) => {
    // history is read only, so the change waits in the live world until going live
    if (shadow) {
      const existing = shadow.entities.get(id);

      if (!existing) return;

      put(shadow, { ...existing, ...updates });
      set({ liveChange: nextLiveChange(new Set([id])) });

      return;
    }

    set((state) => {
      const existing = state.entities.get(id);

      if (!existing) return state;

      const geoChanged = show(state, { ...existing, ...updates });
      scheduleDerivedStateUpdate();

      return {
        lastChange: nextChange({ updatedIds: new Set([id]), deletedIds: new Set(), geoChanged }),
      };
    });
  },

  fetchEntity: async (id) => {
    const mark = pendingFetches.get(id) ?? {};
    pendingFetches.set(id, mark);

    try {
      const response = await worldClient.getEntity({ id });

      if (pendingFetches.get(id) !== mark) return getLiveEntity(id) ?? null;

      pendingFetches.delete(id);

      const entity = response.entity;

      if (!entity) return null;

      const liveChange = nextLiveChange(new Set([id]));

      // While history is shown, a live entity belongs to the live world. The shown instant gains it
      // only if it lacks it and nothing draws it (no position, not a detection): evidence a historic
      // detection refers to, never a live track in the past.
      if (shadow) {
        put(shadow, entity);
        shadow.deletedWhileRewound.delete(id);

        if (entity.geo || isDetectionEntity(entity) || get().entities.has(id)) {
          set({ liveChange });

          return entity;
        }

        fetchedIntoHistory.add(id);
      }

      set((state) => {
        const geoChanged = show(state, entity);
        scheduleDerivedStateUpdate();

        return {
          lastChange: nextChange({ updatedIds: new Set([id]), deletedIds: new Set(), geoChanged }),
          liveChange,
        };
      });

      return entity;
    } catch {
      if (pendingFetches.get(id) === mark) pendingFetches.delete(id);

      return null;
    }
  },

  resortEntities: () => {
    const state = useEntityStore.getState();

    if (state.entities.size === 0) return;

    const { sort } = useLeftPanelStore.getState();
    useEntityStore.setState(computeDerivedState(state.entities, sort));
  },

  applyHistory: (frame, shown) => {
    // From the first frame on, live writes go to the live world. The shown world the frame was
    // diffed against stays as it is until the frame lands. This copies references only: the shown
    // Map keeps its identity.
    if (!shadow) {
      const { entities, detectionEntityIds } = get();

      shadow = {
        entities: new Map(entities),
        detectionEntityIds: new Set(detectionEntityIds),
        deletedWhileRewound: new Set(),
        cleared: false,
      };
    }

    pendingFrame = frame;

    if (shown) pendingShown.push(shown);

    scheduleFlush();
  },

  resumeLive: () => {
    pendingFrame = null;
    pendingShown = [];

    const live = shadow;

    if (!live) return;

    shadow = null;
    fetchedIntoHistory.clear();
    set((state) => {
      const lastChange = showLive(state, live);

      return { lastChange, historyAt: null, ...derivedStateNow(state.entities) };
    });
  },

  reset: () => {
    abortController?.abort();
    abortController = null;

    if (reconnectTimeout) {
      clearTimeout(reconnectTimeout);
      reconnectTimeout = null;
    }

    cancelScheduledFlush();
    cancelDerivedStateUpdate();
    dropLiveBatch();
    previousPositions.clear();
    pendingFetches.clear();
    shadow = null;
    pendingFrame = null;
    pendingShown = [];
    fetchedIntoHistory.clear();
    set({
      historyAt: null,
      entities: new Map(),
      detectionEntityIds: new Set(),
      tracks: [],
      assets: [],
      detections: [],
      stream: STOPPED,
      lastChange: clearedChange(),
    });
  },
}));

useEntityStore.subscribe((state, prev) => {
  if (state.lastChange === prev.lastChange) return;

  const { selectedEntityId, clearSelection } = useSelectionStore.getState();

  if (selectedEntityId && state.lastChange.deletedIds.has(selectedEntityId)) clearSelection();
});

// Fires only for a delete from the stream. A reconnect empties the store before its snapshot
// refills it, and an entity missing in between is not deleted.
export function onEntityDeleted(id: string, deleted: () => void) {
  return useEntityStore.subscribe((state, prev) => {
    if (state.lastChange !== prev.lastChange && state.lastChange.deletedIds.has(id)) deleted();
  });
}

let prevSort = useLeftPanelStore.getState().sort;

useLeftPanelStore.subscribe((state) => {
  const { sort } = state;

  if (sort.field !== prevSort.field || sort.descending !== prevSort.descending) {
    prevSort = sort;
    useEntityStore.getState().resortEntities();
  }
});
