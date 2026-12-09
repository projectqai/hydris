import type { EntityData, EntityLookup } from "../types";
import { AFFILIATION_CODE } from "./cluster-logic";
import type { MapDelta, MapViewState } from "./map-delta";

// Moves only when an input of the clusters changed: a marker field of an entity, or the marker context. A
// delta that changes only labels, health or sectors keeps it, so it can draw with the clusters already drawn.
export type InputVersion = number & { readonly __brand: "InputVersion" };

// SAFETY: a brand on a plain number, and every count starts at zero
const NO_INPUT = 0 as InputVersion;

// a dense row index, reused once the removal that freed it is drawn
export type Slot = number;

export const MARKER_FLAGS = {
  position: 1,
  shape: 2,
  detection: 4,
  child: 8,
} as const;

const INITIAL_CAPACITY = 1024;

const INITIAL_VIEW: MapViewState = { detectionsVisible: false, selectedId: null, trackedId: null };

// The ids and symbols both sides share. A slot keeps its id until the removal that freed it is drawn, so the
// drawn side never shows one entity under another's slot.
type EntityNames = {
  slotById: Map<string, Slot>;
  idBySlot: (string | undefined)[];
  freeSlots: Slot[];
  nextSlot: number;
  symbolCodes: Map<string, number>;
  // by code, where code 0 means no symbol
  symbols: string[];
};

// One side of the table. Per slot, the fields the cluster request and the marker layers read for every entity
// sit in typed columns, and the entity holds everything else. Growing replaces the columns on this object, so
// a reader holding the side always sees the current ones.
export type TableSide = {
  lat: Float64Array;
  lng: Float64Array;
  affiliation: Uint8Array;
  // the interned symbol, 0 for none
  symbol: Uint16Array;
  flags: Uint8Array;
  entities: (EntityData | undefined)[];
  view: MapViewState;
  inputVersion: InputVersion;
  names: EntityNames;
};

// what the screen shows, written only by a commit, with nothing on it that reaches the latest side
export type DrawnSide = TableSide & {
  children: Map<string, Set<string>>;
};

// what one commit moved from latest to drawn, with the drawn rows it replaced
export type Promoted = {
  upserted: ReadonlyMap<string, { before: EntityData | undefined; after: EntityData }>;
  removed: ReadonlyMap<string, EntityData>;
  viewChanged: boolean;
  fullRebuild: boolean;
};

type EntityTable = {
  latest: TableSide;
  drawn: DrawnSide;
  chunkPending: () => boolean;
  apply: (delta: MapDelta) => void;
  // a marker input outside the entities changed: the filter, clustering, detections or force-single ids
  markContextChanged: () => void;
  hasStaged: () => boolean;
  promote: () => Promoted;
};

function createSide(names: EntityNames, capacity: number): TableSide {
  return {
    lat: new Float64Array(capacity),
    lng: new Float64Array(capacity),
    affiliation: new Uint8Array(capacity),
    symbol: new Uint16Array(capacity),
    flags: new Uint8Array(capacity),
    entities: [],
    view: INITIAL_VIEW,
    inputVersion: NO_INPUT,
    names,
  };
}

export function sideCapacity(side: TableSide): number {
  return side.lat.length;
}

function growSide(side: TableSide, capacity: number) {
  const lat = new Float64Array(capacity);
  const lng = new Float64Array(capacity);
  const affiliation = new Uint8Array(capacity);
  const symbol = new Uint16Array(capacity);
  const flags = new Uint8Array(capacity);

  lat.set(side.lat);
  lng.set(side.lng);
  affiliation.set(side.affiliation);
  symbol.set(side.symbol);
  flags.set(side.flags);
  Object.assign(side, { lat, lng, affiliation, symbol, flags });
}

function symbolCode(names: EntityNames, symbol: string | undefined): number {
  if (!symbol) return 0;

  let code = names.symbolCodes.get(symbol);

  if (code === undefined) {
    code = names.symbols.length;
    names.symbolCodes.set(symbol, code);
    names.symbols.push(symbol);
  }

  return code;
}

export function symbolName(side: TableSide, code: number): string | undefined {
  return code === 0 ? undefined : side.names.symbols[code];
}

export function entityById(side: TableSide, id: string): EntityData | undefined {
  const slot = side.names.slotById.get(id);

  return slot === undefined ? undefined : side.entities[slot];
}

export function slotOf(side: TableSide, id: string): Slot | undefined {
  const slot = side.names.slotById.get(id);

  return slot !== undefined && side.entities[slot] ? slot : undefined;
}

export function idAt(side: TableSide, slot: Slot): string | undefined {
  return side.entities[slot] ? side.names.idBySlot[slot] : undefined;
}

export function* sideEntities(side: TableSide): Generator<EntityData> {
  for (const entity of side.entities) if (entity) yield entity;
}

export function sideLookup(side: TableSide): EntityLookup {
  return {
    get: (id) => entityById(side, id),
    has: (id) => entityById(side, id) !== undefined,
    values: () => sideEntities(side),
  };
}

// while clustering is on, a child folds into its root when that root can be a marker
export function foldsIntoRoot(side: TableSide, slot: Slot): boolean {
  const parentId = side.entities[slot]?.assemblyParentId;
  const root = parentId === undefined ? undefined : entityById(side, parentId);

  return !!root?.symbol && !!root.position;
}

// returns true when a marker input of the slot changed
function writeSlot(side: TableSide, slot: Slot, entity: EntityData | undefined): boolean {
  const lat = entity?.position?.lat ?? 0;
  const lng = entity?.position?.lng ?? 0;
  const affiliation = AFFILIATION_CODE[entity?.affiliation ?? "unknown"];
  const symbol = symbolCode(side.names, entity?.symbol);

  const flags = !entity
    ? 0
    : (entity.position ? MARKER_FLAGS.position : 0) |
      (entity.shape ? MARKER_FLAGS.shape : 0) |
      (entity.isDetection ? MARKER_FLAGS.detection : 0) |
      (entity.assemblyParentId ? MARKER_FLAGS.child : 0);

  const changed =
    side.lat[slot] !== lat ||
    side.lng[slot] !== lng ||
    side.affiliation[slot] !== affiliation ||
    side.symbol[slot] !== symbol ||
    side.flags[slot] !== flags ||
    side.entities[slot]?.assemblyParentId !== entity?.assemblyParentId;

  side.lat[slot] = lat;
  side.lng[slot] = lng;
  side.affiliation[slot] = affiliation;
  side.symbol[slot] = symbol;
  side.flags[slot] = flags;
  side.entities[slot] = entity;

  return changed;
}

// A child keeps its place among its parent's children while it stays with that parent. An open assembly
// places its parts on a ring in this order, so an update must not move a part to the end.
function moveChild(drawn: DrawnSide, id: string, from: string | undefined, to: string | undefined) {
  if (from === to) return;

  if (from) {
    const children = drawn.children.get(from);
    children?.delete(id);

    if (children?.size === 0) drawn.children.delete(from);
  }

  if (to) drawn.children.set(to, (drawn.children.get(to) ?? new Set<string>()).add(id));
}

// The map's one copy of the entities, in two sides. The latest side takes every delta at once. The drawn side
// is what the screen shows, and changes only when a commit promotes every staged row together.
export function createEntityTable(): EntityTable {
  const names: EntityNames = {
    slotById: new Map(),
    idBySlot: [],
    freeSlots: [],
    nextSlot: 0,
    symbolCodes: new Map(),
    symbols: [""],
  };

  const latest = createSide(names, INITIAL_CAPACITY);

  const drawn: DrawnSide = {
    ...createSide(names, INITIAL_CAPACITY),
    children: new Map(),
  };

  const staged = new Set<string>();
  let chunkPending = false;
  let viewStaged = false;
  let geoStaged = false;
  let rebuildStaged = false;

  const allocate = (id: string): Slot => {
    const slot = names.freeSlots.pop() ?? names.nextSlot++;
    names.slotById.set(id, slot);
    names.idBySlot[slot] = id;

    if (slot >= sideCapacity(latest)) {
      growSide(latest, sideCapacity(latest) * 2);
      growSide(drawn, sideCapacity(drawn) * 2);
    }

    return slot;
  };

  const removeLatest = (id: string): boolean => {
    const slot = names.slotById.get(id);

    if (slot === undefined || !latest.entities[slot]) return false;

    writeSlot(latest, slot, undefined);
    staged.add(id);

    return true;
  };

  return {
    latest,
    drawn,
    chunkPending: () => chunkPending,
    apply: (delta) => {
      let inputChanged = false;
      const removed = delta.fullRebuild ? [...names.slotById.keys()] : delta.removed;

      for (const id of removed) inputChanged = removeLatest(id) || inputChanged;

      // a root's fold state reads only its own marker fields, so a root that changes it moves the version
      for (const entity of delta.upserts) {
        const slot = names.slotById.get(entity.id) ?? allocate(entity.id);

        if (writeSlot(latest, slot, entity)) inputChanged = true;

        staged.add(entity.id);
      }

      if (delta.view) {
        latest.view = delta.view;
        viewStaged = true;
      }

      geoStaged ||= delta.geoChanged;
      rebuildStaged ||= delta.fullRebuild;
      chunkPending = delta.more;

      if (inputChanged) latest.inputVersion++;
    },
    markContextChanged: () => {
      latest.inputVersion++;
    },
    hasStaged: () => staged.size > 0 || viewStaged || geoStaged,
    promote: () => {
      const upserted = new Map<string, { before: EntityData | undefined; after: EntityData }>();
      const removed = new Map<string, EntityData>();

      for (const id of staged) {
        // SAFETY: an id is staged only after it got a slot, and keeps it until this loop releases it
        const slot = names.slotById.get(id) as Slot;
        const before = drawn.entities[slot];
        const after = latest.entities[slot];

        writeSlot(drawn, slot, after);
        moveChild(drawn, id, before?.assemblyParentId, after?.assemblyParentId);

        if (after) {
          upserted.set(id, { before, after });

          continue;
        }

        if (before) removed.set(id, before);

        names.slotById.delete(id);
        names.idBySlot[slot] = undefined;
        names.freeSlots.push(slot);
      }

      const promoted = { upserted, removed, viewChanged: viewStaged, fullRebuild: rebuildStaged };

      staged.clear();
      drawn.view = latest.view;
      drawn.inputVersion = latest.inputVersion;
      viewStaged = false;
      geoStaged = false;
      rebuildStaged = false;

      return promoted;
    },
  };
}
