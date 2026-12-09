import type { Layer, PickingInfo } from "@deck.gl/core";
import { IconLayer, ScatterplotLayer, TextLayer } from "@deck.gl/layers";

import { ICON_SIZE } from "../constants";
import type { Affiliation, ConnectorHealth, EntityData, EntityFilter, RGBA } from "../types";
import { isHiddenDetection } from "../utils/shape-visibility";
import { getSymbolAtlas, type OverflowEntry } from "../utils/symbol-atlas";
import { createLabelGlyphs, type LabelGlyphs } from "./label-layer";
import { createRowCache, type RowCache } from "./stable-rows";

// one cluster or one marker standing alone, as the grouping placed it
export type GroupedMarker = {
  isCluster: boolean;
  lat: number;
  lng: number;
  clusterId?: number;
  count?: number;
  clusterKey?: string;
  entityId?: string;
  affiliation: Affiliation;
  symbol?: string;
};

type MarkerTraits = {
  affiliation: Affiliation;
  hasSymbol: boolean;
  hasShape: boolean;
  isDetection: boolean;
};

type MarkerFilter = Record<Affiliation, boolean> & {
  shapesVisible: boolean;
  detectionsVisible: boolean;
};

export function passesMarkerFilter(entity: MarkerTraits, filter: MarkerFilter): boolean {
  if (!filter[entity.affiliation] || !entity.hasSymbol) return false;

  if (entity.hasShape && !entity.isDetection && !filter.shapesVisible) return false;

  return !(entity.hasShape && entity.isDetection && !filter.detectionsVisible);
}

function markerTraits(entity: EntityData): MarkerTraits {
  return {
    affiliation: entity.affiliation ?? "unknown",
    hasSymbol: !!entity.symbol,
    hasShape: !!entity.shape,
    isDetection: !!entity.isDetection,
  };
}

// while clustering is on, a child folds into its root when that root can be a marker
function foldRoot(
  entity: EntityData,
  entities: Pick<ReadonlyMap<string, EntityData>, "get">,
): EntityData | undefined {
  const root = entity.assemblyParentId ? entities.get(entity.assemblyParentId) : undefined;

  return root?.symbol && root.position ? root : undefined;
}

const CLUSTER_SYMBOL_SIZE = 44;
const ICON_SIZE_MIN_PIXELS = 8;
const ICON_SIZE_MAX_PIXELS = 64;

const CLUSTER_BG: RGBA = [50, 50, 50, 255];
const ZERO_OFFSET: [number, number] = [0, 0];
const COLOCATION_PRECISION = 1e6;
const ASSEMBLY_RADIUS = 90;
const CONNECTOR_W = ASSEMBLY_RADIUS;
const CONNECTOR_H = 2;

const CONNECTOR_SVG =
  "data:image/svg+xml," +
  encodeURIComponent(
    `<svg xmlns="http://www.w3.org/2000/svg" width="${CONNECTOR_W}" height="${CONNECTOR_H}"><rect width="${CONNECTOR_W}" height="${CONNECTOR_H}" rx="1" fill="rgba(140,180,210,0.6)"/></svg>`,
  );

const CONNECTOR_ICON = {
  url: CONNECTOR_SVG,
  width: CONNECTOR_W,
  height: CONNECTOR_H,
  anchorX: CONNECTOR_W / 2,
  anchorY: 1,
};

function positionKey(position: [number, number]): string {
  return `${Math.round(position[0] * COLOCATION_PRECISION)},${Math.round(position[1] * COLOCATION_PRECISION)}`;
}

function coarsePositionKey(position: [number, number]): string {
  return `${Math.round(position[0] * 1e4)},${Math.round(position[1] * 1e4)}`;
}

function hasCoverage(entity: EntityData): boolean {
  return entity.ellipseRadius !== undefined || !!entity.coverageEntityIds?.length;
}

// SAFETY: the colour literal has four channels and the padding two values, which is what deck reads
const BADGE_TEXT_STYLE = {
  getSize: 12,
  getColor: [255, 255, 255, 255] as RGBA,
  getTextAnchor: "middle" as const,
  getAlignmentBaseline: "center" as const,
  fontFamily: "Inter, system-ui, sans-serif",
  fontWeight: "600",
  fontSettings: { sdf: true, fontSize: 64, buffer: 8, radius: 16, cutoff: 0.2 },
  background: true,
  getBackgroundColor: CLUSTER_BG,
  backgroundPadding: [4, 2] as [number, number],
  pickable: false,
} as const;

// dark disc so the status color doesn't read as an affiliation (red/green/yellow)
const HEALTH_DOT_COLOR: Record<ConnectorHealth, string> = {
  healthy: "rgb(52,211,153)",
  degraded: "rgb(251,191,36)",
  failed: "rgb(248,113,113)",
};

const HEALTH_SEVERITY: Record<ConnectorHealth, number> = {
  healthy: 0,
  degraded: 1,
  failed: 2,
};

type HealthChipIcon = {
  url: string;
  width: number;
  height: number;
  anchorX: number;
  anchorY: number;
};

function healthChipIcon(health: ConnectorHealth): HealthChipIcon {
  const svg =
    `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16">` +
    `<circle cx="8" cy="8" r="7" fill="rgb(32,33,36)" stroke="rgba(255,255,255,0.85)" stroke-width="1"/>` +
    `<circle cx="8" cy="8" r="3.6" fill="${HEALTH_DOT_COLOR[health]}"/></svg>`;

  return {
    url: "data:image/svg+xml," + encodeURIComponent(svg),
    width: 16,
    height: 16,
    anchorX: 8,
    anchorY: 8,
  };
}

const HEALTH_CHIP_ICONS: Record<ConnectorHealth, HealthChipIcon> = {
  healthy: healthChipIcon("healthy"),
  degraded: healthChipIcon("degraded"),
  failed: healthChipIcon("failed"),
};

const HEALTH_BADGE_OFFSET = -14;

const MILSYMBOL_COLORS_RGBA: Record<Affiliation, RGBA> = {
  blue: [128, 224, 255, 255],
  red: [255, 128, 128, 255],
  neutral: [170, 255, 170, 255],
  unknown: [255, 255, 128, 255],
  unclassified: [156, 163, 175, 255],
};

function getAffiliationColorRGBA(affiliation: Affiliation | undefined): RGBA {
  return MILSYMBOL_COLORS_RGBA[affiliation ?? "unknown"];
}

type EntityRenderData = {
  entity: EntityData;
  position: [number, number];
  iconKey: string;
  size: number;
  overflow?: OverflowEntry;
};

type ClusterRenderData = {
  id: string;
  lat: number;
  lng: number;
  position: [number, number];
  count: number;
  symbol?: string;
  affiliation?: Affiliation;
  iconKey?: string;
  size?: number;
  radius: number;
  pixelOffset: [number, number];
  lineColor: RGBA;
  textColor: RGBA;
  overflow?: OverflowEntry;
  holdsSelected?: boolean;
};

type ClusterAttributes = {
  length: number;
  attributes: {
    getPosition: { value: Float64Array; size: 2 };
    getRadius: { value: Float32Array; size: 1 };
    getLineColor: { value: Uint8Array; size: 4; normalized: true };
  };
};

// built once per kept row array, so a render that keeps the clusters hands deck.gl the same data
const clusterAttributes = new WeakMap<ClusterRenderData[], ClusterAttributes>();

function affiliationClusterAttributes(rows: ClusterRenderData[]): ClusterAttributes {
  const cached = clusterAttributes.get(rows);

  if (cached) return cached;

  const positions = new Float64Array(rows.length * 2);
  const radii = new Float32Array(rows.length);
  const lineColors = new Uint8Array(rows.length * 4);

  rows.forEach((c, i) => {
    positions.set(c.position, i * 2);
    radii[i] = c.radius;
    lineColors.set(c.lineColor, i * 4);
  });

  const data: ClusterAttributes = {
    length: rows.length,
    attributes: {
      getPosition: { value: positions, size: 2 },
      getRadius: { value: radii, size: 1 },
      getLineColor: { value: lineColors, size: 4, normalized: true },
    },
  };

  clusterAttributes.set(rows, data);

  return data;
}

type MarkerOptions = {
  entities: MarkerEntities;
  filter: EntityFilter;
  selectedId: string | null;
  shapesVisible: boolean;
  detectionsVisible: boolean;
  clusteringEnabled: boolean;
  zoom: number;
  pickable?: boolean;
  placementActive?: boolean;
  overlapOffsets?: OverlapOffsets | null;
  openAssemblyId?: string | null;
  onEntityClick?: (id: string) => boolean;
  onClusterClick?: (clusterId: string, lat: number, lng: number, expansionZoom: number) => boolean;
  onOverlapSpread?: (offsets: OverlapOffsets) => void;
  onAssemblyExpand?: (rootId: string) => void;
};

type OverlapOffsets = Map<string, [number, number]>;

type ConnectorLine = {
  position: [number, number];
  offset: [number, number];
  angle: number;
};

type MarkerLayers = {
  layers: Layer[];
  selectionData: {
    entity: EntityData;
    sizePixels: number;
    offsetX: number;
    offsetY: number;
  } | null;
  labelData: {
    id: string;
    position: [number, number];
    label: string;
    offsetY: number;
    pixelOffset?: [number, number];
  }[];
  labelText: {
    id: string;
    label: string;
    offsetY: number;
    pixelOffset?: [number, number];
  }[];
  coverageEntities: EntityData[];
  // entities drawn as their own marker, not folded into a cluster
  renderedEntityIds: Set<string>;
  // the open root is folded into a cluster
  openAssemblyClustered: boolean;
  selectedAssemblyId: string | null;
};

// what the marker builder keeps between builds
export type MarkerBuilder = {
  keepRows: RowCache;
  entityAtlas: ReturnType<typeof getSymbolAtlas>;
  clusterAtlas: ReturnType<typeof getSymbolAtlas>;
  atlasVersion: number;
  assemblySpreadCache: { key: string; offsets: OverlapOffsets } | null;
  labelGlyphs: LabelGlyphs;
  // a symbol new to an atlas finished drawing, so its icons must build again
  onAtlasReady: () => void;
};

export function createMarkerBuilder(onAtlasReady: () => void): MarkerBuilder {
  const builder: MarkerBuilder = {
    keepRows: createRowCache(),
    entityAtlas: getSymbolAtlas(ICON_SIZE),
    clusterAtlas: getSymbolAtlas(CLUSTER_SYMBOL_SIZE),
    atlasVersion: 0,
    assemblySpreadCache: null,
    labelGlyphs: createLabelGlyphs(),
    onAtlasReady: () => {
      builder.atlasVersion++;
      onAtlasReady();
    },
  };

  return builder;
}

// the entities the markers are built from, looked up by id and never scanned
export type MarkerEntities = {
  get: (id: string) => EntityData | undefined;
  has: (id: string) => boolean;
  // the parts of an assembly root that is itself present
  childrenOf: (rootId: string) => readonly string[] | undefined;
};

// what one grouping draws, clusters first and then every marker that stands alone
export type MarkerSource = {
  markers: GroupedMarker[];
  clusterHolding: (id: string) => GroupedMarker | undefined;
};

export function buildMarkerLayers(
  builder: MarkerBuilder,
  options: MarkerOptions,
  source: MarkerSource,
): MarkerLayers {
  const {
    entities,
    filter,
    selectedId,
    shapesVisible,
    detectionsVisible,
    clusteringEnabled,
    zoom,
    pickable = true,
    placementActive = false,
    overlapOffsets = null,
    openAssemblyId = null,
  } = options;

  const { keepRows, atlasVersion } = builder;

  const selectedEntity = selectedId ? entities.get(selectedId) : undefined;

  const selectedRoot =
    selectedEntity && clusteringEnabled ? foldRoot(selectedEntity, entities) : undefined;

  const holderId =
    selectedRoot && openAssemblyId !== selectedRoot.id ? selectedRoot.id : selectedId;

  const integerZoom = Math.floor(zoom);

  const assemblyChildrenOf = {
    get: entities.childrenOf,
    has: (rootId: string) => entities.childrenOf(rootId) !== undefined,
  };

  const { markers } = source;
  const clusterHoldingSelection = holderId ? source.clusterHolding(holderId) : undefined;

  const renderEntities: EntityRenderData[] = [];
  const renderClusters: ClusterRenderData[] = [];
  const coverageEntities: EntityData[] = [];

  const labelData: {
    id: string;
    position: [number, number];
    label: string;
    offsetY: number;
    pixelOffset?: [number, number];
  }[] = [];

  const renderedEntityIds = new Set<string>();

  // draws a marker and records it in one step, so the drawn set outline visibility reads can't drift
  const pushRenderedEntity = (data: EntityRenderData) => {
    renderEntities.push(data);
    renderedEntityIds.add(data.entity.id);
  };

  const markerFilter = { ...filter.tracks, shapesVisible, detectionsVisible };

  const hiddenAsSingle = (entity: EntityData) =>
    isHiddenDetection(entity, detectionsVisible, selectedId) ||
    (entity.shape && !entity.isDetection && !shapesVisible);

  const drawsWhenExpanded = (child: EntityData) =>
    passesMarkerFilter(markerTraits(child), markerFilter);

  const { entityAtlas, clusterAtlas } = builder;
  let needsAtlasUpdate = false;

  for (const marker of markers) {
    if (marker.isCluster) {
      const affiliationColor = getAffiliationColorRGBA(marker.affiliation);
      const count = marker.count ?? 0;

      const clusterData: ClusterRenderData = {
        id: `${marker.clusterKey}-${marker.clusterId}`,
        lat: marker.lat,
        lng: marker.lng,
        position: [marker.lng, marker.lat],
        count,
        symbol: marker.symbol,
        affiliation: marker.affiliation,
        radius: count < 100 ? 18 : count < 1000 ? 22 : 26,
        pixelOffset: [12, -12],
        lineColor: affiliationColor,
        textColor: affiliationColor,
        holdsSelected: marker === clusterHoldingSelection,
      };

      if (marker.symbol && clusterAtlas) {
        const wasNew = !clusterAtlas.hasSymbol(marker.symbol);
        const iconKey = clusterAtlas.getOrCreate(marker.symbol);

        if (wasNew) needsAtlasUpdate = true;

        const overflowData = clusterAtlas.getOverflowData(marker.symbol);
        const mapping = clusterAtlas.getEntry(iconKey);

        if (overflowData) {
          clusterData.iconKey = iconKey;
          clusterData.size =
            CLUSTER_SYMBOL_SIZE * Math.sqrt(overflowData.height / overflowData.width);
          clusterData.pixelOffset = [overflowData.width / 2 - 4, -(overflowData.height / 2) + 4];
          clusterData.overflow = overflowData;
        } else if (mapping && mapping.width > 0 && mapping.height > 0) {
          clusterData.iconKey = iconKey;
          clusterData.size = CLUSTER_SYMBOL_SIZE * Math.sqrt(mapping.height / mapping.width);
          clusterData.pixelOffset = [mapping.width / 2 - 4, -(mapping.height / 2) + 4];
        }
      }

      renderClusters.push(clusterData);
    } else {
      const entityId = marker.entityId!;
      const entity = entities.get(entityId);
      const symbol = entity?.symbol ?? marker.symbol;

      if (!symbol) continue;

      if (entity && hiddenAsSingle(entity)) continue;

      if (entityAtlas) {
        const wasNew = !entityAtlas.hasSymbol(symbol);
        const iconKey = entityAtlas.getOrCreate(symbol);

        if (wasNew) needsAtlasUpdate = true;

        const overflowData = entityAtlas.getOverflowData(symbol);
        const mapping = entityAtlas.getEntry(iconKey);

        if (overflowData) {
          const size = ICON_SIZE * Math.sqrt(overflowData.height / overflowData.width);

          const position: [number, number] = entity
            ? [entity.position!.lng, entity.position!.lat]
            : [marker.lng, marker.lat];

          const renderEntity: EntityData = entity ?? {
            id: entityId,
            position: { lat: marker.lat, lng: marker.lng },
            affiliation: marker.affiliation,
            symbol,
          };

          pushRenderedEntity({
            entity: renderEntity,
            position,
            iconKey,
            size,
            overflow: overflowData,
          });

          if (entity?.label) {
            labelData.push({
              id: entity.id,
              position: [entity.position!.lng, entity.position!.lat],
              label: entity.label,
              offsetY: overflowData.height,
            });
          }
        } else if (mapping && mapping.width > 0 && mapping.height > 0) {
          const size = ICON_SIZE * Math.sqrt(mapping.height / mapping.width);

          const position: [number, number] = entity
            ? [entity.position!.lng, entity.position!.lat]
            : [marker.lng, marker.lat];

          const renderEntity: EntityData = entity ?? {
            id: entityId,
            position: { lat: marker.lat, lng: marker.lng },
            affiliation: marker.affiliation,
            symbol,
          };

          pushRenderedEntity({
            entity: renderEntity,
            position,
            iconKey,
            size,
          });

          if (entity?.label) {
            labelData.push({
              id: entity.id,
              position: [entity.position!.lng, entity.position!.lat],
              label: entity.label,
              offsetY: mapping.height,
            });
          }
        }
      }

      if (entity && hasCoverage(entity)) coverageEntities.push(entity);
    }
  }

  // an open assembly's parts are never clustered, so they are drawn here
  let openAssemblyClustered = false;

  if (clusteringEnabled && openAssemblyId !== null) {
    if (!renderedEntityIds.has(openAssemblyId)) {
      // a root can be missing between snapshots, so the assembly closes only when the clusters leave out a
      // root that is present
      openAssemblyClustered = entities.has(openAssemblyId);
    } else {
      for (const childId of assemblyChildrenOf.get(openAssemblyId) ?? []) {
        if (renderedEntityIds.has(childId)) continue;

        const child = entities.get(childId);

        if (!child?.symbol || !drawsWhenExpanded(child)) continue;

        if (entityAtlas) {
          const wasNew = !entityAtlas.hasSymbol(child.symbol);
          const iconKey = entityAtlas.getOrCreate(child.symbol);

          if (wasNew) needsAtlasUpdate = true;

          const overflowData = entityAtlas.getOverflowData(child.symbol) ?? undefined;
          const mapping = overflowData ? null : entityAtlas.getEntry(iconKey);
          const dims = overflowData ?? mapping;

          if (dims && dims.width > 0 && dims.height > 0) {
            const size = ICON_SIZE * Math.sqrt(dims.height / dims.width);

            pushRenderedEntity({
              entity: child,
              position: [child.position!.lng, child.position!.lat],
              iconKey,
              size,
              overflow: overflowData,
            });

            if (child.label) {
              labelData.push({
                id: child.id,
                position: [child.position!.lng, child.position!.lat],
                label: child.label,
                offsetY: dims.height,
              });
            }
          }
        }

        if (hasCoverage(child)) coverageEntities.push(child);
      }
    }
  }

  // Build overlap badges for stacked entities (same idea as cluster count badges).
  // When individual entities sit under a cluster at the same position, the badge
  // shows the combined total so the count stays consistent across zoom levels.
  type OverlapBadge = { position: [number, number]; count: number; pixelOffset: [number, number] };

  const overlapBadges: OverlapBadge[] = [];
  const stackedEntityIds = new Set<string>();

  let assemblyAutoSpread: OverlapOffsets | null = null;
  let connectorLines: ConnectorLine[] = [];

  if (clusteringEnabled && openAssemblyId !== null) {
    const rootId = openAssemblyId;
    const children = assemblyChildrenOf.get(rootId);
    const rootRender = children && renderEntities.find((r) => r.entity.id === rootId);

    if (children && rootRender) {
      const childSet = new Set(children);
      const rootKey = coarsePositionKey(rootRender.position);

      // every colocated entity, not only the parts, so siblings move aside
      const colocated = renderEntities.filter(
        (r) => r.entity.id !== rootId && coarsePositionKey(r.position) === rootKey,
      );

      if (colocated.length > 0) {
        const cacheKey = rootId + ":" + colocated.map((c) => c.entity.id).join(",");

        if (builder.assemblySpreadCache?.key === cacheKey) {
          assemblyAutoSpread = builder.assemblySpreadCache.offsets;
        } else {
          // Children on the inner ring, non-children on an outer ring
          const childItems = colocated.filter((c) => childSet.has(c.entity.id));
          const siblingItems = colocated.filter((c) => !childSet.has(c.entity.id));
          assemblyAutoSpread = new Map();
          assemblyAutoSpread.set(rootId, [0, 0]);
          const childStep = (2 * Math.PI) / childItems.length;

          for (let j = 0; j < childItems.length; j++) {
            const angle = j * childStep - Math.PI / 2;

            assemblyAutoSpread.set(childItems[j]!.entity.id, [
              ASSEMBLY_RADIUS * Math.cos(angle),
              ASSEMBLY_RADIUS * Math.sin(angle),
            ]);
          }

          const siblingRadius = ASSEMBLY_RADIUS * 1.6;
          const siblingStep = siblingItems.length > 0 ? (2 * Math.PI) / siblingItems.length : 0;

          for (let j = 0; j < siblingItems.length; j++) {
            const angle = j * siblingStep - Math.PI / 2;

            assemblyAutoSpread.set(siblingItems[j]!.entity.id, [
              siblingRadius * Math.cos(angle),
              siblingRadius * Math.sin(angle),
            ]);
          }

          builder.assemblySpreadCache = { key: cacheKey, offsets: assemblyAutoSpread };
        }

        for (const [id, offset] of assemblyAutoSpread) {
          if (id === rootId) continue;

          if (!childSet.has(id)) continue;

          connectorLines.push({
            position: rootRender.position,
            offset: [offset[0] / 2, offset[1] / 2],
            angle: Math.atan2(offset[1], offset[0]) * (180 / Math.PI),
          });
        }
      }
    }
  } else {
    builder.assemblySpreadCache = null;
  }

  // assembly and overlap offsets move different entities, so one map holds both
  let effectiveOverlapOffsets: OverlapOffsets | null = null;

  if (assemblyAutoSpread || overlapOffsets) {
    effectiveOverlapOffsets = new Map();

    if (overlapOffsets) for (const [k, v] of overlapOffsets) effectiveOverlapOffsets.set(k, v);

    if (assemblyAutoSpread)
      for (const [k, v] of assemblyAutoSpread) effectiveOverlapOffsets.set(k, v);
  }

  // deck compares a trigger by its own keys and a Map has none, so the trigger lists both spreads, each of
  // which keeps its identity until it changes
  const pixelOffsetTrigger = [overlapOffsets, assemblyAutoSpread];

  if (overlapOffsets && overlapOffsets.size > 0) {
    const entries = [...overlapOffsets.entries()];
    const anchorEntity = renderEntities.find((r) => r.entity.id === entries[0]![0]);

    if (anchorEntity) {
      for (const [, offset] of entries) {
        if (offset[0] === 0 && offset[1] === 0) continue;

        connectorLines.push({
          position: anchorEntity.position,
          offset: [offset[0] / 2, offset[1] / 2],
          angle: Math.atan2(offset[1], offset[0]) * (180 / Math.PI),
        });
      }
    }
  }

  // count badges on stacked markers that are not spread, and none while clustering is off
  if (clusteringEnabled) {
    const clusterCountByPosition = new Map<string, number>();

    for (const cluster of renderClusters) {
      const key = coarsePositionKey(cluster.position);
      clusterCountByPosition.set(key, (clusterCountByPosition.get(key) ?? 0) + cluster.count);
    }

    const positionGroups = new Map<string, EntityRenderData[]>();

    for (const entity of renderEntities) {
      if (effectiveOverlapOffsets?.has(entity.entity.id)) continue;

      const key = positionKey(entity.position);
      let group = positionGroups.get(key);

      if (!group) {
        group = [];
        positionGroups.set(key, group);
      }

      group.push(entity);
    }

    for (const group of positionGroups.values()) {
      const entityCount = group.length;
      const cKey = coarsePositionKey(group[0]!.position);
      const clusterCount = clusterCountByPosition.get(cKey) ?? 0;
      const totalCount = entityCount + clusterCount;

      if (totalCount < 2) continue;

      if (entityCount >= 2) {
        for (const entity of group) stackedEntityIds.add(entity.entity.id);
      }

      if (entityCount === 0) continue;

      overlapBadges.push({
        position: group[0]!.position,
        count: totalCount,
        pixelOffset: [14, -14],
      });
    }
  }

  for (const re of renderEntities) {
    const children = assemblyChildrenOf.get(re.entity.id);

    if (!clusteringEnabled || !children || openAssemblyId === re.entity.id) continue;

    const parts = children.filter((id) => {
      const child = entities.get(id);

      return !!child && !renderedEntityIds.has(id) && drawsWhenExpanded(child);
    }).length;

    if (parts === 0) continue;

    overlapBadges.push({
      position: re.position,
      count: parts + 1,
      pixelOffset: [14, -14],
    });
  }

  const overlapBadgePositions = new Set(overlapBadges.map((b) => coarsePositionKey(b.position)));

  const symbolClusters: ClusterRenderData[] = [];
  const overflowClusters: ClusterRenderData[] = [];
  const affiliationClusters: ClusterRenderData[] = [];
  const badgeClusters: ClusterRenderData[] = [];

  for (let i = 0; i < renderClusters.length; i++) {
    const c = renderClusters[i]!;

    if (c.overflow) overflowClusters.push(c);
    else if (c.iconKey) symbolClusters.push(c);
    else affiliationClusters.push(c);

    if (c.overflow || c.iconKey) {
      const cKey = coarsePositionKey(c.position);

      if (!overlapBadgePositions.has(cKey)) badgeClusters.push(c);
    }
  }

  const affiliationRows = keepRows("affiliation-clusters", affiliationClusters);

  let selectionData: {
    entity: EntityData;
    sizePixels: number;
    offsetX: number;
    offsetY: number;
  } | null = null;

  if (selectedEntity && entityAtlas) {
    const selectedRender =
      renderEntities.find((r) => r.entity.id === selectedId) ??
      renderEntities.find((r) => r.entity.id === holderId);

    if (selectedRender) {
      const overflow = selectedRender.overflow;
      const mapping = overflow ? null : entityAtlas.getEntry(selectedRender.iconKey);
      const dims = overflow ?? mapping;

      if (dims && dims.width > 0 && dims.height > 0) {
        const renderedH = ICON_SIZE * Math.sqrt(dims.height / dims.width);
        const renderedW = ICON_SIZE * Math.sqrt(dims.width / dims.height);
        const renderedAnchorX = (dims.anchorX / dims.width) * renderedW;
        const renderedAnchorY = (dims.anchorY / dims.height) * renderedH;

        const spreadOffset = effectiveOverlapOffsets?.get(selectedRender.entity.id) ?? null;
        selectionData = {
          entity: { ...selectedEntity, position: selectedRender.entity.position },
          sizePixels: Math.max(renderedW, renderedH),
          offsetX: renderedW / 2 - renderedAnchorX + (spreadOffset?.[0] ?? 0),
          offsetY: renderedH / 2 - renderedAnchorY + (spreadOffset?.[1] ?? 0),
        };
      }
    }
  }

  // a shape draws its own selection, so only markers are framed through their cluster
  const holdingCluster =
    selectedEntity && !selectedEntity.shape && !selectionData
      ? renderClusters.find((c) => c.holdsSelected)
      : undefined;

  if (selectedEntity && holdingCluster) {
    let sizePixels = 0;
    let offsetX = 0;
    let offsetY = 0;
    let isValid = true;

    if (holdingCluster.iconKey && clusterAtlas) {
      const dims = holdingCluster.overflow ?? clusterAtlas.getEntry(holdingCluster.iconKey);

      if (dims && dims.width > 0 && dims.height > 0) {
        const renderedH = CLUSTER_SYMBOL_SIZE * Math.sqrt(dims.height / dims.width);
        const renderedW = CLUSTER_SYMBOL_SIZE * Math.sqrt(dims.width / dims.height);
        sizePixels = Math.max(renderedW, renderedH);
        offsetX = renderedW / 2 - (dims.anchorX / dims.width) * renderedW;
        offsetY = renderedH / 2 - (dims.anchorY / dims.height) * renderedH;
      } else {
        isValid = false;
      }
    } else {
      const strokeWidth = 2;
      sizePixels = holdingCluster.radius * 2 + strokeWidth;
    }

    if (isValid) {
      selectionData = {
        entity: {
          ...selectedEntity,
          position: { lat: holdingCluster.lat, lng: holdingCluster.lng },
        },
        sizePixels,
        offsetX,
        offsetY,
      };
    }
  }

  if (selectedEntity && !selectionData && !holdingCluster && entityAtlas) {
    const entity = selectedEntity;

    // a selected shape stands in for its marker, except a detection's, which draws its marker as well
    if (entity.symbol && (!entity.shape || entity.isDetection)) {
      const wasNew = !entityAtlas.hasSymbol(entity.symbol);
      const iconKey = entityAtlas.getOrCreate(entity.symbol);

      if (wasNew) needsAtlasUpdate = true;

      const overflow = entityAtlas.getOverflowData(entity.symbol) ?? undefined;
      const mapping = overflow ? null : entityAtlas.getEntry(iconKey);
      const dims = overflow ?? mapping;

      if (dims && dims.width > 0 && dims.height > 0) {
        const renderedH = ICON_SIZE * Math.sqrt(dims.height / dims.width);
        const renderedW = ICON_SIZE * Math.sqrt(dims.width / dims.height);
        const renderedAnchorX = (dims.anchorX / dims.width) * renderedW;
        const renderedAnchorY = (dims.anchorY / dims.height) * renderedH;

        if (!renderedEntityIds.has(entity.id)) {
          pushRenderedEntity({
            entity,
            position: [entity.position!.lng, entity.position!.lat],
            iconKey,
            size: ICON_SIZE * Math.sqrt(dims.height / dims.width),
            overflow,
          });

          if (entity.label) {
            labelData.push({
              id: entity.id,
              position: [entity.position!.lng, entity.position!.lat],
              label: entity.label,
              offsetY: dims.height,
            });
          }

          if (hasCoverage(entity)) coverageEntities.push(entity);
        }

        selectionData = {
          entity,
          sizePixels: Math.max(renderedW, renderedH),
          offsetX: renderedW / 2 - renderedAnchorX,
          offsetY: renderedH / 2 - renderedAnchorY,
        };
      }
    }
  }

  if (needsAtlasUpdate) {
    entityAtlas?.onReady(builder.onAtlasReady);
    clusterAtlas?.onReady(builder.onAtlasReady);
  }

  const handleEntityClick = (info: PickingInfo): boolean => {
    if (!info.object) return false;

    // SAFETY: this handler sits only on the entity icon layers, whose rows are EntityRenderData
    const clicked = info.object as EntityRenderData;
    const clickedId = clicked.entity.id;

    if (placementActive) return options.onEntityClick?.(clickedId) ?? false;

    // a click on a collapsed assembly root selects it and opens it
    if (clusteringEnabled && assemblyChildrenOf.has(clickedId) && openAssemblyId !== clickedId) {
      const handled = options.onEntityClick?.(clickedId) ?? false;

      if (handled) options.onAssemblyExpand?.(clickedId);

      return handled;
    }

    if (effectiveOverlapOffsets?.has(clickedId)) {
      return options.onEntityClick?.(clickedId) ?? false;
    }

    const clickedKey = positionKey(clicked.position);

    const colocated = renderEntities.filter(
      (other) => other.entity.id !== clickedId && positionKey(other.position) === clickedKey,
    );

    if (colocated.length > 0) {
      const group = [clicked, ...colocated];
      const angleStep = (2 * Math.PI) / group.length;
      const newOffsets: OverlapOffsets = new Map();

      for (let i = 0; i < group.length; i++) {
        const angle = i * angleStep - Math.PI / 2;

        newOffsets.set(group[i]!.entity.id, [
          ASSEMBLY_RADIUS * Math.cos(angle),
          ASSEMBLY_RADIUS * Math.sin(angle),
        ]);
      }

      options.onOverlapSpread?.(newOffsets);

      return true;
    }

    return options.onEntityClick?.(clickedId) ?? false;
  };

  const handleClusterClick = (info: PickingInfo): boolean => {
    if (!info.object) return false;

    // SAFETY: this handler sits only on the symbol cluster layers, whose rows are ClusterRenderData
    const data = info.object as ClusterRenderData;

    return options.onClusterClick?.(data.id, data.lat, data.lng, integerZoom + 2) ?? false;
  };

  const handleAffiliationClusterClick = (info: PickingInfo): boolean => {
    if (info.index < 0) return false;

    const data = affiliationClusters[info.index];

    if (!data) return false;

    return options.onClusterClick?.(data.id, data.lat, data.lng, integerZoom + 2) ?? false;
  };

  const textureParameters = {
    minFilter: "linear" as const,
    magFilter: "linear" as const,
    mipmapFilter: "linear" as const,
  };

  const fallbackEntities = effectiveOverlapOffsets
    ? renderEntities.filter((e) => !effectiveOverlapOffsets.has(e.entity.id))
    : renderEntities;

  const entityFallbackLayer = new ScatterplotLayer<EntityRenderData>({
    id: "entity-fallback-dots",
    data: keepRows("entity-fallback-dots", fallbackEntities),
    visible: fallbackEntities.length > 0,
    getPosition: (d) => d.position,
    getRadius: 4,
    radiusUnits: "pixels",
    getFillColor: (d) => getAffiliationColorRGBA(d.entity.affiliation),
    pickable: false,
  });

  const atlasEntities = renderEntities.filter((e) => !e.overflow);
  const overflowEntities = renderEntities.filter((e) => e.overflow);

  const entityAtlasData = entityAtlas?.getImageData();
  const entityAtlasMapping = entityAtlas?.getMapping() ?? {};
  const clusterAtlasData = clusterAtlas?.getImageData();
  const clusterAtlasMapping = clusterAtlas?.getMapping() ?? {};

  const connectorLayer = new IconLayer<ConnectorLine>({
    id: "assembly-connectors",
    data: keepRows("assembly-connectors", connectorLines),
    visible: connectorLines.length > 0,
    getPosition: (d) => d.position,
    getPixelOffset: (d) => d.offset,
    getIcon: () => CONNECTOR_ICON,
    getSize: CONNECTOR_H,
    sizeUnits: "pixels",
    getAngle: (d) => -d.angle,
    pickable: false,
  });

  type HealthBadge = {
    position: [number, number];
    health: ConnectorHealth;
    offset: [number, number];
  };

  // stacked connectors land on one pixel so keep the worst, not whichever draws last
  const healthByPoint = new Map<string, HealthBadge>();

  for (const re of renderEntities) {
    const h = re.entity.health;

    if (h !== "degraded" && h !== "failed") continue;

    const o = effectiveOverlapOffsets?.get(re.entity.id);

    const offset: [number, number] = o
      ? [o[0] + HEALTH_BADGE_OFFSET, o[1] + HEALTH_BADGE_OFFSET]
      : [HEALTH_BADGE_OFFSET, HEALTH_BADGE_OFFSET];

    const key = `${positionKey(re.position)}:${offset[0]},${offset[1]}`;
    const existing = healthByPoint.get(key);

    if (!existing || HEALTH_SEVERITY[h] > HEALTH_SEVERITY[existing.health]) {
      healthByPoint.set(key, { position: re.position, health: h, offset });
    }
  }

  const healthBadges = [...healthByPoint.values()];

  const layers: Layer[] = [
    entityFallbackLayer,
    connectorLayer,
    ...(!entityAtlasData
      ? []
      : [
          new IconLayer<EntityRenderData>({
            id: "entities",
            data: keepRows("entities", atlasEntities),
            visible: atlasEntities.length > 0,
            getPosition: (d) => d.position,
            getPixelOffset: (d) => effectiveOverlapOffsets?.get(d.entity.id) ?? ZERO_OFFSET,
            // SAFETY: deck loads an ImageData atlas at runtime but types the prop as a url or texture only
            iconAtlas: entityAtlasData as unknown as string,
            iconMapping: entityAtlasMapping,
            getIcon: (d) => d.iconKey,
            getSize: (d) => d.size,
            sizeUnits: "pixels",
            sizeMinPixels: ICON_SIZE_MIN_PIXELS,
            sizeMaxPixels: ICON_SIZE_MAX_PIXELS,
            pickable,
            autoHighlight: true,
            highlightColor: [59, 130, 246, 80],
            onClick: handleEntityClick,
            onIconError: (error) => console.error("[IconLayer] ICON ERROR:", error),
            alphaCutoff: 0.001,
            textureParameters,
            updateTriggers: {
              getIcon: atlasVersion,
              getPixelOffset: pixelOffsetTrigger,
            },
            parameters: {
              depthCompare: "always",
              depthWriteEnabled: false,
            },
          }),
        ]),
    new IconLayer<EntityRenderData>({
      id: "entities-overflow",
      data: keepRows("entities-overflow", overflowEntities),
      visible: overflowEntities.length > 0,
      getPosition: (d) => d.position,
      getPixelOffset: (d) => effectiveOverlapOffsets?.get(d.entity.id) ?? ZERO_OFFSET,
      getIcon: (d) => ({
        url: d.overflow!.dataUrl,
        width: d.overflow!.width,
        height: d.overflow!.height,
        anchorX: d.overflow!.anchorX,
        anchorY: d.overflow!.anchorY,
      }),
      getSize: (d) => d.size,
      sizeUnits: "pixels",
      sizeMinPixels: ICON_SIZE_MIN_PIXELS,
      sizeMaxPixels: ICON_SIZE_MAX_PIXELS,
      pickable,
      autoHighlight: true,
      highlightColor: [59, 130, 246, 80],
      onClick: handleEntityClick,
      onIconError: (error) => console.error("[IconLayer] OVERFLOW ICON ERROR:", error),
      alphaCutoff: 0.001,
      textureParameters,
      updateTriggers: {
        getPixelOffset: pixelOffsetTrigger,
      },
      parameters: {
        depthCompare: "always",
        depthWriteEnabled: false,
      },
    }),
    ...(!clusterAtlasData
      ? []
      : [
          new IconLayer<ClusterRenderData>({
            id: "symbol-clusters",
            data: keepRows("symbol-clusters", symbolClusters),
            visible: symbolClusters.length > 0,
            getPosition: (d) => d.position,
            // SAFETY: deck loads an ImageData atlas at runtime but types the prop as a url or texture only
            iconAtlas: clusterAtlasData as unknown as string,
            iconMapping: clusterAtlasMapping,
            getIcon: (d) => d.iconKey!,
            getSize: (d) => d.size!,
            sizeUnits: "pixels",
            sizeMinPixels: ICON_SIZE_MIN_PIXELS,
            sizeMaxPixels: ICON_SIZE_MAX_PIXELS,
            pickable,
            autoHighlight: true,
            highlightColor: [59, 130, 246, 80],
            onClick: handleClusterClick,
            onIconError: (error) => console.error("[IconLayer] CLUSTER ICON ERROR:", error),
            alphaCutoff: 0.001,
            textureParameters,
            updateTriggers: {
              getIcon: atlasVersion,
            },
            parameters: {
              depthCompare: "always",
              depthWriteEnabled: false,
            },
          }),
        ]),
    new IconLayer<ClusterRenderData>({
      id: "symbol-clusters-overflow",
      data: keepRows("symbol-clusters-overflow", overflowClusters),
      visible: overflowClusters.length > 0,
      getPosition: (d) => d.position,
      getIcon: (d) => ({
        url: d.overflow!.dataUrl,
        width: d.overflow!.width,
        height: d.overflow!.height,
        anchorX: d.overflow!.anchorX,
        anchorY: d.overflow!.anchorY,
      }),
      getSize: (d) => d.size!,
      sizeUnits: "pixels",
      sizeMinPixels: ICON_SIZE_MIN_PIXELS,
      sizeMaxPixels: ICON_SIZE_MAX_PIXELS,
      pickable,
      autoHighlight: true,
      highlightColor: [59, 130, 246, 80],
      onClick: handleClusterClick,
      onIconError: (error) => console.error("[IconLayer] OVERFLOW CLUSTER ICON ERROR:", error),
      alphaCutoff: 0.001,
      textureParameters,
      parameters: {
        depthCompare: "always",
        depthWriteEnabled: false,
      },
    }),
    new TextLayer<ClusterRenderData>({
      id: "cluster-badges",
      data: keepRows("cluster-badges", badgeClusters),
      visible: badgeClusters.length > 0,
      getPosition: (d) => d.position,
      getText: (d) => (d.count < 1000 ? String(d.count) : `${Math.round(d.count / 1000)}k`),
      getPixelOffset: (d) => d.pixelOffset,
      ...BADGE_TEXT_STYLE,
    }),
    new TextLayer<OverlapBadge>({
      id: "overlap-badges",
      data: keepRows("overlap-badges", overlapBadges),
      visible: overlapBadges.length > 0,
      getPosition: (d) => d.position,
      getText: (d) => String(d.count),
      getPixelOffset: (d) => d.pixelOffset,
      ...BADGE_TEXT_STYLE,
    }),
    new ScatterplotLayer({
      id: "affiliation-clusters",
      data: affiliationClusterAttributes(affiliationRows),
      visible: affiliationClusters.length > 0,
      radiusUnits: "pixels",
      filled: true,
      getFillColor: CLUSTER_BG,
      stroked: true,
      lineWidthMinPixels: 2,
      pickable,
      autoHighlight: true,
      highlightColor: [59, 130, 246, 80],
      onClick: handleAffiliationClusterClick,
    }),
    new TextLayer<ClusterRenderData>({
      id: "affiliation-cluster-labels",
      data: affiliationRows,
      visible: affiliationClusters.length > 0,
      getPosition: (d) => d.position,
      getText: (d) => (d.count < 1000 ? String(d.count) : `${Math.round(d.count / 1000)}k`),
      getSize: 12,
      getColor: (d) => d.textColor,
      getTextAnchor: "middle",
      getAlignmentBaseline: "center",
      fontFamily: "Inter, system-ui, sans-serif",
      fontWeight: "500",
      fontSettings: { sdf: true, fontSize: 64, buffer: 8, radius: 16, cutoff: 0.2 },
      outlineWidth: 2,
      outlineColor: [0, 0, 0, 255],
      pickable: false,
    }),
    new IconLayer<HealthBadge>({
      id: "connector-health-badges",
      data: keepRows("connector-health-badges", healthBadges),
      visible: healthBadges.length > 0,
      getPosition: (d) => d.position,
      getPixelOffset: (d) => d.offset,
      getIcon: (d) => HEALTH_CHIP_ICONS[d.health],
      getSize: 16,
      sizeUnits: "pixels",
      pickable: false,
      alphaCutoff: 0.001,
      textureParameters,
      updateTriggers: {
        getPixelOffset: pixelOffsetTrigger,
      },
      parameters: {
        depthCompare: "always",
        depthWriteEnabled: false,
      },
    }),
  ];

  // Apply pixel offsets to spread labels, hide stacked (non-spread) labels
  const MAX_SPREAD_LABEL_LENGTH = 20;

  for (let i = labelData.length - 1; i >= 0; i--) {
    const label = labelData[i]!;
    const offset = effectiveOverlapOffsets?.get(label.id);

    if (offset) {
      label.pixelOffset = offset;

      if (label.label.length > MAX_SPREAD_LABEL_LENGTH) {
        label.label = label.label.slice(0, MAX_SPREAD_LABEL_LENGTH) + "...";
      }
    } else if (stackedEntityIds.has(label.id)) {
      labelData.splice(i, 1);
    }
  }

  // without positions, so labels that only move keep the same text rows and deck skips their text layout
  const labelText = labelData.map(({ id, label, offsetY, pixelOffset }) => ({
    id,
    label,
    offsetY,
    pixelOffset,
  }));

  return {
    layers,
    selectionData,
    labelData: keepRows("labels", labelData),
    labelText: keepRows("label-text", labelText),
    coverageEntities,
    renderedEntityIds,
    openAssemblyClustered,
    selectedAssemblyId: selectedRoot?.id ?? null,
  };
}
