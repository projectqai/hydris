import type { Feature, Point } from "geojson";
import Supercluster from "supercluster";

import type { Affiliation } from "../types";

const CLUSTER_RADIUS = 100;
const CLUSTER_MAX_ZOOM = 15;
const SYMBOL_CLUSTER_MIN_ZOOM = 13;
const AFFILIATION_CLUSTER_MIN_ZOOM = 10;
const CLUSTER_NODE_SIZE = 128;
const CLUSTER_MIN_POINTS = 3;
const WORLD_BOUNDS: [number, number, number, number] = [-180, -85, 180, 85];

// clusters still form at zoom 15, so markers stand alone only from the next one
export const FIRST_UNCLUSTERED_ZOOM = CLUSTER_MAX_ZOOM + 1;

export const AFFILIATION_CODE = {
  blue: 0,
  red: 1,
  neutral: 2,
  unknown: 3,
  unclassified: 4,
} as const satisfies Record<Affiliation, number>;

export const AFFILIATION_NAME = [
  "blue",
  "red",
  "neutral",
  "unknown",
  "unclassified",
] as const satisfies readonly Affiliation[];

export type GroupKind = "all" | "affiliation" | "symbol";

export function groupKindAt(integerZoom: number): GroupKind {
  if (integerZoom >= SYMBOL_CLUSTER_MIN_ZOOM) return "symbol";

  if (integerZoom >= AFFILIATION_CLUSTER_MIN_ZOOM) return "affiliation";

  return "all";
}

// the worker keeps nothing between requests, so each one carries every drawable marker of its data version
export type ClusterRequest = {
  version: number;
  zoom: number;
  clustering: boolean;
  lat: Float64Array<ArrayBuffer>;
  lng: Float64Array<ArrayBuffer>;
  group: Int32Array<ArrayBuffer>;
  single: Uint8Array<ArrayBuffer>;
};

export const SINGLE = -1;

export type ClusterRows = {
  length: number;
  lat: Float64Array<ArrayBuffer>;
  lng: Float64Array<ArrayBuffer>;
  count: Int32Array<ArrayBuffer>;
  group: Int32Array<ArrayBuffer>;
  clusterId: Int32Array<ArrayBuffer>;
};

export type ClusterAnswer = {
  version: number;
  zoom: number;
  rows: ClusterRows;
  membership: Int32Array<ArrayBuffer>;
};

type PointProperties = { point: number };

export function answerClusterRequest(request: ClusterRequest): ClusterAnswer {
  const { version, zoom, clustering, lat, lng, group, single } = request;
  const membership = new Int32Array(lat.length).fill(SINGLE);
  const rowLat: number[] = [];
  const rowLng: number[] = [];
  const rowCount: number[] = [];
  const rowGroup: number[] = [];
  const clusterIds: number[] = [];

  if (clustering && zoom <= CLUSTER_MAX_ZOOM) {
    const pointsByGroup = new Map<number, Feature<Point, PointProperties>[]>();

    for (let point = 0; point < lat.length; point++) {
      if (single[point]) continue;

      const code = group[point]!;
      let points = pointsByGroup.get(code);

      if (!points) {
        points = [];
        pointsByGroup.set(code, points);
      }

      points.push({
        type: "Feature",
        geometry: { type: "Point", coordinates: [lng[point]!, lat[point]!] },
        properties: { point },
      });
    }

    // Supercluster indexes zoom levels from 0 and throws below it, so a map zoomed out below 0 clusters as at 0.
    const clusterZoom = Math.max(zoom, 0);

    for (const [code, points] of pointsByGroup) {
      const index = new Supercluster<PointProperties>({
        radius: CLUSTER_RADIUS,
        minZoom: clusterZoom,
        maxZoom: clusterZoom,
        minPoints: CLUSTER_MIN_POINTS,
        nodeSize: CLUSTER_NODE_SIZE,
      });

      index.load(points);

      for (const feature of index.getClusters(WORLD_BOUNDS, clusterZoom)) {
        if (!("cluster" in feature.properties)) continue;

        const row = rowCount.length;
        // SAFETY: Supercluster always builds a cluster's coordinates as a [lng, lat] pair, but GeoJSON types
        // them as number[]
        const [clusterLng, clusterLat] = feature.geometry.coordinates as [number, number];

        rowLat.push(clusterLat);
        rowLng.push(clusterLng);
        rowCount.push(feature.properties.point_count);
        rowGroup.push(code);
        clusterIds.push(feature.properties.cluster_id);

        for (const leaf of index.getLeaves(feature.properties.cluster_id, Infinity)) {
          membership[leaf.properties.point] = row;
        }
      }
    }
  }

  return {
    version,
    zoom,
    rows: {
      length: rowCount.length,
      lat: Float64Array.from(rowLat),
      lng: Float64Array.from(rowLng),
      count: Int32Array.from(rowCount),
      group: Int32Array.from(rowGroup),
      clusterId: Int32Array.from(clusterIds),
    },
    membership,
  };
}

export function requestTransfer(request: ClusterRequest): ArrayBuffer[] {
  return [request.lat.buffer, request.lng.buffer, request.group.buffer, request.single.buffer];
}

export function answerTransfer(answer: ClusterAnswer): ArrayBuffer[] {
  const { rows, membership } = answer;

  return [rows.lat, rows.lng, rows.count, rows.group, rows.clusterId, membership].map(
    (column) => column.buffer,
  );
}
