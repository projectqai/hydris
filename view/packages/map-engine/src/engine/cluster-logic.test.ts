import { describe, expect, it } from "vitest";

import type { GroupedMarker, MarkerSource } from "../layers/marker-layers";
import type { Affiliation, EntityData } from "../types";
import { drawWorld } from "./drawn-markers-fixture";
import { drawnMarkerSource } from "./marker-grouping";

type MarkerContext = {
  tracks: Record<Affiliation, boolean>;
  shapesVisible: boolean;
  detectionsVisible: boolean;
  clusteringEnabled: boolean;
  unclusteredIds: readonly string[];
};

type Marker = {
  id: string;
  lat: number;
  lng: number;
  affiliation: Affiliation;
  symbol?: string | null;
  hasShape?: boolean;
  isDetection?: boolean;
};

const AREA = { type: "point", position: { lat: 0, lng: 0 } } as const;

function entities(markers: Marker[]): Map<string, EntityData> {
  return new Map(
    markers.map((m) => [
      m.id,
      {
        id: m.id,
        position: { lat: m.lat, lng: m.lng },
        affiliation: m.affiliation,
        symbol: m.symbol === null ? undefined : (m.symbol ?? "SFGPU------"),
        shape: m.hasShape ? AREA : undefined,
        isDetection: m.isDetection,
      },
    ]),
  );
}

const ALL_ON: MarkerContext = {
  tracks: { blue: true, red: true, neutral: true, unknown: true, unclassified: true },
  shapesVisible: true,
  detectionsVisible: true,
  clusteringEnabled: true,
  unclusteredIds: [],
};

type Overrides = Partial<Omit<MarkerContext, "tracks">> & Partial<Record<Affiliation, boolean>>;

function contextWith({
  blue,
  red,
  neutral,
  unknown,
  unclassified,
  ...rest
}: Overrides): MarkerContext {
  const tracks = { blue, red, neutral, unknown, unclassified };

  return {
    ...ALL_ON,
    ...rest,
    tracks: {
      ...ALL_ON.tracks,
      ...Object.fromEntries(Object.entries(tracks).filter(([, on]) => on !== undefined)),
    },
  };
}

// the map engine's whole round trip of request, answer and drawing, with the worker answering in place
function clusterWorld(world: EntityData[], context: MarkerContext, zoom: number): MarkerSource {
  const drawn = drawWorld(world, { ...context, zoom });

  return drawnMarkerSource(drawn.side, drawn.grouping, drawn.context, Math.floor(zoom));
}

function cluster(markers: Marker[], context: MarkerContext = ALL_ON, zoom = 5): MarkerSource {
  return clusterWorld([...entities(markers).values()], context, zoom);
}

// Spread entities geographically so they don't cluster
function makeEntity(
  id: string,
  affiliation: Affiliation,
  index: number,
  opts?: { hasShape?: boolean; isDetection?: boolean; symbol?: string | null },
): Marker {
  return { id, lat: 10 + index * 10, lng: 10 + index * 10, affiliation, ...opts };
}

function visibleEntityIds(markers: Marker[], context: MarkerContext, zoom = 5) {
  return cluster(markers, context, zoom)
    .markers.filter((r) => !r.isCluster)
    .map((r) => r.entityId);
}

describe("entity visibility filtering", () => {
  describe("affiliation toggles", () => {
    const markers = [
      makeEntity("blue-1", "blue", 0),
      makeEntity("red-1", "red", 1),
      makeEntity("neutral-1", "neutral", 2),
      makeEntity("unknown-1", "unknown", 3),
    ];

    it("toggling off an affiliation hides only those entities", () => {
      const ids = visibleEntityIds(markers, contextWith({ blue: false }));
      expect(ids).not.toContain("blue-1");
      expect(ids).toContain("red-1");
      expect(ids).toContain("neutral-1");
      expect(ids).toContain("unknown-1");
    });
  });

  describe("shape vs detection visibility", () => {
    const markers = [
      makeEntity("track", "blue", 0),
      makeEntity("geoshape", "blue", 1, { hasShape: true }),
      makeEntity("detection-shape", "red", 2, { hasShape: true, isDetection: true }),
    ];

    it("shapesVisible=false hides shapes but not detection shapes", () => {
      const ids = visibleEntityIds(markers, contextWith({ shapesVisible: false }));
      expect(ids).toContain("track");
      expect(ids).not.toContain("geoshape");
      expect(ids).toContain("detection-shape");
    });

    it("detectionsVisible=false hides detection shapes but not plain shapes", () => {
      const ids = visibleEntityIds(markers, contextWith({ detectionsVisible: false }));
      expect(ids).toContain("track");
      expect(ids).toContain("geoshape");
      expect(ids).not.toContain("detection-shape");
    });
  });

  describe("radar tracks: isDetection without hasShape", () => {
    // Radar tracks have detection component but render as point entities, not shapes.
    // They must NOT be hidden by the detections toggle.
    const markers = [
      makeEntity("radar-track-1", "unknown", 0, { isDetection: true }),
      makeEntity("radar-track-2", "unknown", 1, { isDetection: true }),
      makeEntity("radar-sensor", "blue", 2),
    ];

    it("radar tracks stay visible when detectionsVisible=false", () => {
      const ids = visibleEntityIds(markers, contextWith({ detectionsVisible: false }));
      expect(ids).toContain("radar-track-1");
      expect(ids).toContain("radar-track-2");
      expect(ids).toContain("radar-sensor");
    });

    it("radar tracks are hidden only by their affiliation toggle", () => {
      const ids = visibleEntityIds(markers, contextWith({ unknown: false }));
      expect(ids).not.toContain("radar-track-1");
      expect(ids).not.toContain("radar-track-2");
      expect(ids).toContain("radar-sensor");
    });
  });

  describe("entities without symbols are excluded", () => {
    it("null symbol entities never appear in results", () => {
      const ids = visibleEntityIds(
        [makeEntity("no-sym", "blue", 0, { symbol: null }), makeEntity("has-sym", "blue", 1)],
        ALL_ON,
      );

      expect(ids).not.toContain("no-sym");
      expect(ids).toContain("has-sym");
    });
  });

  describe("filter consistency across zoom levels", () => {
    // below 10 everything clusters together, 10-12 by affiliation, 13-15 by symbol, and each filters alike
    const markers = [
      makeEntity("blue-1", "blue", 0),
      makeEntity("red-1", "red", 1),
      makeEntity("shape-1", "blue", 2, { hasShape: true }),
      makeEntity("detection-1", "red", 3, { hasShape: true, isDetection: true }),
    ];

    const context = contextWith({ red: false, shapesVisible: false });

    for (const zoom of [5, 11, 14]) {
      it(`zoom ${zoom}: same filtering regardless of grouping`, () => {
        const ids = visibleEntityIds(markers, context, zoom);

        expect(ids).toContain("blue-1");
        expect(ids).not.toContain("red-1");
        expect(ids).not.toContain("shape-1");
        expect(ids).not.toContain("detection-1");
      });
    }
  });

  describe("clustering toggle", () => {
    // stacked at one point: they cluster when on, and must not when off
    const markers: Marker[] = [
      { id: "a", lat: 10, lng: 10, affiliation: "blue" },
      { id: "b", lat: 10, lng: 10, affiliation: "blue" },
      { id: "c", lat: 10, lng: 10, affiliation: "blue" },
      { id: "d", lat: 10, lng: 10, affiliation: "blue" },
    ];

    it("collapses stacked entities into a cluster when on", () => {
      expect(cluster(markers).markers.some((r) => r.isCluster)).toBe(true);
    });

    it("renders every entity individually when off, even when stacked", () => {
      const results = cluster(markers, contextWith({ clusteringEnabled: false })).markers;
      expect(results.every((r) => !r.isCluster)).toBe(true);
      expect(results.map((r) => r.entityId).sort()).toEqual(["a", "b", "c", "d"]);
    });
  });
});

describe("groups", () => {
  // four points per affiliation and symbol pair, all at one spot, so only the grouping tells them apart
  const stack = (prefix: string, affiliation: Affiliation, symbol: string, lat: number): Marker[] =>
    [0, 1, 2, 3].map((i) => ({
      id: `${prefix}${i}`,
      lat: lat + i * 0.00001,
      lng: 10.72,
      affiliation,
      symbol,
    }));

  const markers = [
    ...stack("blue-tank", "blue", "SFGPUCA---", 59.33),
    ...stack("red-tank", "red", "SHGPUCA---", 59.33),
    ...stack("red-boat", "red", "SHSPXM----", 59.33),
  ];

  const rows = (results: GroupedMarker[]) =>
    results
      .flatMap((r) => (r.isCluster ? [[r.clusterKey, r.affiliation, r.symbol, r.count]] : []))
      .sort();

  it("clusters everything together below zoom 10, in the unknown colour", () => {
    expect(rows(cluster(markers, ALL_ON, 9).markers)).toEqual([["all", "unknown", undefined, 12]]);
  });

  it("clusters by affiliation from zoom 10 to 12", () => {
    expect(rows(cluster(markers, ALL_ON, 12).markers)).toEqual([
      ["blue", "blue", undefined, 4],
      ["red", "red", undefined, 8],
    ]);
  });

  it("clusters by symbol from zoom 13 to 15, in the unknown colour", () => {
    expect(rows(cluster(markers, ALL_ON, 15).markers)).toEqual([
      ["SFGPUCA---", "unknown", "SFGPUCA---", 4],
      ["SHGPUCA---", "unknown", "SHGPUCA---", 4],
      ["SHSPXM----", "unknown", "SHSPXM----", 4],
    ]);
  });

  it("draws every marker on its own from zoom 16", () => {
    expect(cluster(markers, ALL_ON, 16).markers.filter((r) => !r.isCluster)).toHaveLength(12);
  });
});

describe("data changes", () => {
  const track = (affiliation: Affiliation, lat = 69.65, lng = 18.96): Marker[] => [
    { id: "t1", lat, lng, affiliation },
    makeEntity("n1", "neutral", 3),
  ];

  const singles = (results: GroupedMarker[]) =>
    results.flatMap((r) => (r.isCluster ? [] : [[r.entityId, r.affiliation, r.lat, r.lng]]));

  it.each([5, 11, 14])("a track turning red in place at zoom %i takes red's filter", (zoom) => {
    const noRed = contextWith({ red: false });
    cluster(track("blue"), noRed, zoom);

    expect(singles(cluster(track("red"), noRed, zoom).markers)).toEqual([
      ["n1", "neutral", 40, 40],
    ]);
  });

  it.each([5, 11, 14])("a track turning red in place at zoom %i turns red", (zoom) => {
    expect(singles(cluster(track("red"), ALL_ON, zoom).markers)).toContainEqual([
      "t1",
      "red",
      69.65,
      18.96,
    ]);
  });

  it("a move is drawn where the track went", () => {
    expect(singles(cluster(track("blue", 70.12, 23.41), ALL_ON, 11).markers)).toContainEqual([
      "t1",
      "blue",
      70.12,
      23.41,
    ]);
  });
});

describe("the cluster holding an entity", () => {
  const stack = (
    prefix: string,
    size: number,
    lat: number,
    lng: number,
    affiliation: Affiliation,
  ) =>
    Array.from({ length: size }, (_, i) => ({
      id: `${prefix}${i}`,
      lat: lat + i * 0.0001,
      lng: lng + i * 0.0002,
      affiliation,
      symbol: `S${prefix}GPU-----`,
    }));

  const markers: Marker[] = [
    ...stack("a", 3, 69.65, 18.96, "blue"),
    ...stack("b", 4, 59.33, 10.72, "red"),
    { id: "lone", lat: 52.1, lng: 4.3, affiliation: "neutral" },
  ];

  const held = (result: MarkerSource, id: string) => {
    const holding = result.clusterHolding(id);

    return holding ? [holding.count, Math.round(holding.lat)] : null;
  };

  it.each([5, 11, 14])("names each entity's own cluster at zoom %i", (zoom) => {
    const result = cluster(markers, ALL_ON, zoom);

    expect(held(result, "a1")).toEqual([3, 70]);
    expect(held(result, "b2")).toEqual([4, 59]);
    expect(held(result, "lone")).toBeNull();
    expect(held(result, "not-on-the-map")).toBeNull();
  });

  it.each([11, 14])(
    "names the entity's cluster, not a nearer one from another group, at zoom %i",
    (zoom) => {
      const crossed = [
        ...stack("b", 4, 59.33, 10.72, "red"),
        ...stack("a", 3, 59.3299, 10.7198, "blue"),
      ];

      expect(held(cluster(crossed, ALL_ON, zoom), "b0")).toEqual([4, 59]);
    },
  );

  it("names the cluster that holds the entity when another one lies nearer", () => {
    // zoom 12 clusters around seeds in input order, within about 0.0172 degrees of longitude
    const r = 0.0172;

    const at = (id: string, k: number): Marker => ({
      id,
      lat: 59.33,
      lng: 10.72 + k * r,
      affiliation: "red",
    });

    const line = [
      at("seed", 0),
      at("w1", -0.5),
      at("w2", -0.5),
      at("edge", 0.95),
      at("x1", 1.2),
      at("x2", 1.25),
      at("x3", 1.3),
    ];

    expect(held(cluster(line, ALL_ON, 12), "edge")).toEqual([4, 59]);
  });
});

describe("unclustered entities", () => {
  // stacked at one point, so they cluster unless excluded
  const markers: Marker[] = [
    { id: "a", lat: 10, lng: 10, affiliation: "blue" },
    { id: "b", lat: 10, lng: 10, affiliation: "blue" },
    { id: "c", lat: 10, lng: 10, affiliation: "blue" },
    { id: "anchor", lat: 10, lng: 10, affiliation: "blue" },
  ];

  it("emits an excluded entity on its own and leaves it out of the count", () => {
    const results = cluster(markers, contextWith({ unclusteredIds: ["anchor"] })).markers;

    expect(results.filter((r) => !r.isCluster).map((r) => r.entityId)).toEqual(["anchor"]);
    expect(results.filter((r) => r.isCluster).map((r) => r.count)).toEqual([3]);
  });

  it("still hides an excluded entity that the filter rejects", () => {
    const results = cluster(markers, contextWith({ blue: false, unclusteredIds: ["anchor"] }));

    expect(results.markers).toEqual([]);
  });
});

describe("assembly parts", () => {
  const root: EntityData = { id: "root", position: { lat: 10, lng: 10 }, symbol: "SFGPU------" };
  const part: EntityData = { ...root, id: "part", assemblyParentId: "root" };

  const ids = (clusteringEnabled: boolean) =>
    clusterWorld([root, part], contextWith({ clusteringEnabled }), 5).markers.map(
      (r) => r.entityId,
    );

  it("folds a part into its root while clustering is on", () => {
    expect(ids(true)).toEqual(["root"]);
  });

  it("draws a part on its own while clustering is off", () => {
    expect(ids(false)).toEqual(["root", "part"]);
  });
});
