import { _compareProps, type Layer } from "@deck.gl/core";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";

import type { EntityData } from "../types";
import { createAssemblyRules } from "./assembly-rules";
import {
  drawWorld,
  renderMarkers as renderClusters,
  type WorldOptions as RenderOptions,
} from "./drawn-markers-fixture";

// the symbol atlas draws on a canvas, which this environment stands in for
beforeAll(() => {
  const ctx = { clearRect() {}, drawImage() {}, getImageData: () => ({ data: [] }) };

  vi.spyOn(console, "warn").mockImplementation(() => {});
  vi.stubGlobal("document", { createElement: () => ({ getContext: () => ctx }) });
  vi.stubGlobal(
    "Image",
    class {
      set src(_v: string) {}
    },
  );
});

afterAll(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

// the cluster centre the drawn grouping puts nearest an entity
function clusterAround(entities: EntityData[], zoom: number, near: EntityData) {
  const { grouping } = drawWorld(entities, { zoom });

  if (grouping.kind !== "clusters") throw new Error("no clusters were drawn");

  const { rows } = grouping.answer;

  const centres = Array.from({ length: rows.length }, (_, row) => ({
    lat: rows.lat[row]!,
    lng: rows.lng[row]!,
  }));

  const distance = ({ lat, lng }: { lat: number; lng: number }) =>
    Math.hypot(lat - near.position!.lat, lng - near.position!.lng);

  return centres.sort((a, b) => distance(a) - distance(b))[0]!;
}

// the assembly rules as the map runs them after each build
function createRules() {
  const onCollapse = vi.fn();
  const onExpand = vi.fn();
  const apply = createAssemblyRules({ onCollapse, onExpand });

  const render = (entities: EntityData[], options: RenderOptions = {}) => {
    const result = renderClusters(entities, options);

    apply({
      selectedId: options.selectedId ?? null,
      clusteringEnabled: options.clusteringEnabled ?? true,
      openAssemblyId: options.openAssemblyId ?? null,
      openAssemblyClustered: result.openAssemblyClustered,
      selectedAssemblyId: result.selectedAssemblyId,
      renderedEntityIds: result.renderedEntityIds,
    });

    return result;
  };

  return { render, onCollapse, onExpand };
}

const ids = (entities: { id: string }[]) => entities.map((entity) => entity.id).sort();

const root: EntityData = {
  id: "root",
  position: { lat: 61.37, lng: 9.21 },
  symbol: "SFGPU-----",
  affiliation: "blue",
};

describe("expanded assembly children", () => {
  it("get the same coverage handling as entities drawn on their own", () => {
    const soloCam: EntityData = {
      id: "solo.cam",
      position: { lat: 61.42, lng: 9.48 },
      symbol: "SFGPUSR---",
      affiliation: "blue",
      coverageEntityIds: ["solo.cone"],
    };

    const children: EntityData[] = [
      {
        id: "child.cam",
        position: { lat: 61.36, lng: 9.23 },
        symbol: "SFGPUSR---",
        affiliation: "blue",
        assemblyParentId: "root",
        coverageEntityIds: ["child.cone"],
      },
      {
        id: "child.es",
        position: { lat: 61.38, lng: 9.19 },
        symbol: "SFGPES----",
        affiliation: "blue",
        assemblyParentId: "root",
        ellipseRadius: 250,
      },
      {
        id: "child.plain",
        position: { lat: 61.35, lng: 9.2 },
        symbol: "SFGPU-----",
        affiliation: "blue",
        assemblyParentId: "root",
      },
    ];

    const { coverageEntities, renderedEntityIds } = renderClusters([root, soloCam, ...children], {
      selectedId: "child.cam",
      openAssemblyId: "root",
    });

    expect(renderedEntityIds.has("child.cam")).toBe(true);
    expect(ids(coverageEntities)).toEqual(["child.cam", "child.es", "solo.cam"]);
  });

  it("pass the same filters as entities drawn on their own", () => {
    const children: EntityData[] = [
      {
        id: "child.hostile",
        position: { lat: 61.36, lng: 9.23 },
        symbol: "SHGPU-----",
        affiliation: "red",
        assemblyParentId: "root",
      },
      {
        id: "child.detection",
        position: { lat: 61.38, lng: 9.19 },
        symbol: "SHAP------",
        affiliation: "red",
        isDetection: true,
        assemblyParentId: "root",
      },
      {
        id: "child.point",
        position: { lat: 61.39, lng: 9.17 },
        symbol: "SUAP------",
        affiliation: "unknown",
        isDetection: true,
        assemblyParentId: "root",
      },
      {
        id: "child.ray",
        position: { lat: 61.34, lng: 9.25 },
        symbol: "SUAP------",
        affiliation: "unknown",
        isDetection: true,
        shape: {
          type: "polyline",
          points: [
            { lat: 61.33, lng: 9.24 },
            { lat: 61.35, lng: 9.27 },
          ],
        },
        assemblyParentId: "root",
      },
      {
        id: "child.friend",
        position: { lat: 61.35, lng: 9.2 },
        symbol: "SFGPUSR---",
        affiliation: "blue",
        assemblyParentId: "root",
      },
    ];

    const solo: EntityData[] = [
      {
        ...children[0]!,
        id: "solo.hostile",
        assemblyParentId: undefined,
        position: { lat: 61.5, lng: 9.6 },
      },
      {
        ...children[2]!,
        id: "solo.point",
        assemblyParentId: undefined,
        position: { lat: 61.1, lng: 9.0 },
      },
    ];

    const { renderedEntityIds } = renderClusters([root, ...children, ...solo], {
      tracks: { red: false },
      detectionsVisible: false,
      openAssemblyId: "root",
    });

    expect([...renderedEntityIds].sort()).toEqual([
      "child.friend",
      "child.point",
      "root",
      "solo.point",
    ]);
  });
});

describe("collapsed assembly children", () => {
  const children: EntityData[] = [
    {
      id: "child.a",
      position: { lat: 61.36, lng: 9.23 },
      symbol: "SFGPUSR---",
      affiliation: "blue",
      assemblyParentId: "root",
    },
    {
      id: "child.b",
      position: { lat: 61.38, lng: 9.19 },
      symbol: "SFGPES----",
      affiliation: "blue",
      assemblyParentId: "root",
    },
  ];

  it("fold into a root that is drawn as a marker", () => {
    const { renderedEntityIds } = renderClusters([root, ...children]);

    expect([...renderedEntityIds]).toEqual(["root"]);
  });

  it("keep a part a path is anchored to as its own marker, left off the root's badge", () => {
    const { renderedEntityIds, layers } = renderClusters([root, ...children], {
      unclusteredIds: ["child.b"],
    });

    expect([...renderedEntityIds].sort()).toEqual(["child.b", "root"]);
    expect(badgeCounts(layers)).toEqual([2]);
  });

  it("draw on their own when the root can never be a marker", () => {
    const symbolless: EntityData = { ...root, symbol: undefined };

    const { renderedEntityIds } = renderClusters([symbolless, ...children]);

    expect([...renderedEntityIds].sort()).toEqual(["child.a", "child.b"]);
  });

  const badgeCounts = (layers: { id: string; props: unknown }[]) => {
    const badges = layers.find((layer) => layer.id === "overlap-badges");
    // SAFETY: the overlap badge layer draws one row per badge, each with the count it shows
    const rows = (badges?.props as { data?: { count: number }[] } | undefined)?.data ?? [];

    return rows.map((b) => b.count);
  };

  const mixed: EntityData[] = [
    {
      id: "child.friend",
      position: { lat: 61.36, lng: 9.23 },
      symbol: "SFGPUSR---",
      affiliation: "blue",
      assemblyParentId: "root",
    },
    {
      id: "child.hostile",
      position: { lat: 61.38, lng: 9.19 },
      symbol: "SHGPUCI---",
      affiliation: "red",
      assemblyParentId: "root",
    },
    {
      id: "child.nosymbol",
      position: { lat: 61.35, lng: 9.24 },
      affiliation: "blue",
      assemblyParentId: "root",
    },
  ];

  it("count on the badge only the parts that expanding draws", () => {
    const collapsed = renderClusters([root, ...mixed], { tracks: { red: false } });

    const expanded = renderClusters([root, ...mixed], {
      tracks: { red: false },
      openAssemblyId: "root",
    });

    expect(badgeCounts(collapsed.layers)).toEqual([2]);
    expect(expanded.renderedEntityIds.size).toBe(2);
  });

  it("show no badge when expanding would draw no part", () => {
    const { layers } = renderClusters([root, ...mixed.slice(1)], { tracks: { red: false } });

    expect(badgeCounts(layers)).toEqual([]);
  });
});

describe("an open assembly", () => {
  const parts: EntityData[] = [
    {
      id: "part.cam",
      position: { lat: 61.36, lng: 9.23 },
      symbol: "SFGPUSR---",
      affiliation: "blue",
      assemblyParentId: "root",
    },
    {
      id: "part.es",
      position: { lat: 61.38, lng: 9.19 },
      symbol: "SFGPES----",
      affiliation: "blue",
      assemblyParentId: "root",
    },
  ];

  // close enough to the root to share a cluster with it at zoom 9.4, apart at 14.3
  const neighbours: EntityData[] = [9.212, 9.214, 9.216].map((lng, i) => ({
    id: `neighbour${i}`,
    position: { lat: 61.371 + i * 0.001, lng },
    symbol: "SFGPUSR---",
    affiliation: "blue",
  }));

  const group = [root, ...parts, ...neighbours];
  const opened = { selectedId: "root", openAssemblyId: "root" };

  it("closes once its root is drawn inside a cluster", () => {
    const map = createRules();

    map.render(group, opened);

    expect(map.onCollapse).not.toHaveBeenCalled();

    map.render(group, { ...opened, zoom: 9.4 });

    expect(map.onCollapse.mock.calls).toEqual([["root"]]);
  });

  it("closes when clustering is turned off", () => {
    const map = createRules();

    map.render(group, opened);
    map.render(group, { ...opened, clusteringEnabled: false });

    expect(map.onCollapse.mock.calls).toEqual([["root"]]);
  });

  // a reconnect empties the world until the new snapshot
  it("stays open while its root is missing between snapshots", () => {
    const map = createRules();

    map.render(group, opened);
    map.render([], opened);

    const back = map.render(group, opened);

    expect(map.onCollapse).not.toHaveBeenCalled();
    expect(back.renderedEntityIds.has("part.cam")).toBe(true);
  });
});

describe("a stack spread", () => {
  const stack: EntityData[] = ["track.k", "track.m", "track.q"].map((id) => ({
    id,
    position: { lat: 59.318734, lng: 18.072861 },
    symbol: "SHGPUCI---",
    affiliation: "red",
  }));

  const spread = new Map<string, [number, number]>([
    ["track.m", [0, -90]],
    ["track.k", [77.94, 45]],
    ["track.q", [-77.94, 45]],
  ]);

  const symbolsMove = (before: { layers: Layer[] }, after: { layers: Layer[] }) =>
    ["entities", "entities-overflow"].map((id) => {
      const trigger = (result: { layers: Layer[] }) =>
        result.layers.find((layer) => layer.id === id)?.props.updateTriggers?.getPixelOffset ?? {};

      return (
        _compareProps({
          oldProps: trigger(before),
          newProps: trigger(after),
          triggerName: "getPixelOffset",
        }) !== false
      );
    });

  it("moves the symbols when it opens and when it closes", () => {
    const closed = renderClusters(stack, { zoom: 15.6 });
    const opened = renderClusters(stack, { zoom: 15.6, overlapOffsets: spread });
    const closedAgain = renderClusters(stack, { zoom: 15.6 });

    expect(symbolsMove(closed, opened)).toEqual([true, true]);
    expect(symbolsMove(opened, closedAgain)).toEqual([true, true]);
  });

  it("leaves the symbols alone while it stays open", () => {
    const opened = renderClusters(stack, { zoom: 15.6, overlapOffsets: spread });
    const stillOpen = renderClusters(stack, { zoom: 15.6, overlapOffsets: spread });

    expect(symbolsMove(opened, stillOpen)).toEqual([false, false]);
  });
});

describe("a selected entity that is not drawn as its own marker", () => {
  const cams: EntityData[] = [9.21, 9.212, 9.214, 9.216].map((lng, i) => ({
    id: `cam${i}`,
    label: `Cam ${i}`,
    position: { lat: 61.37 + i * 0.001, lng },
    symbol: "SFGPUSR---",
    affiliation: "blue",
    coverageEntityIds: [`cone${i}`],
  }));

  // a second group about 45 km away, so it is a cluster of its own at every test zoom
  const trucks: EntityData[] = [9.91, 9.913, 9.916, 9.919].map((lng, i) => ({
    id: `truck${i}`,
    position: { lat: 61.61 - i * 0.001, lng },
    symbol: "SFGPUCI---",
    affiliation: "blue",
  }));

  it("frames the cluster that holds it, not a nearer or another one", () => {
    // edge2 is in edge0's cluster but sits nearer the centre of edge4's
    const edge: EntityData[] = [9.5, 9.4588, 9.6236, 9.6785, 9.706, 9.7335].map((lng, i) => ({
      id: `edge${i}`,
      position: { lat: 61.37, lng },
      symbol: "SFGPUCI---",
      affiliation: "blue",
    }));

    const own = clusterAround(edge, 9.4, edge[0]!);
    const next = clusterAround(edge, 9.4, edge[4]!);

    expect(clusterAround(edge, 9.4, edge[2]!)).toEqual(next);

    for (const [selectedId, holder] of [
      ["edge2", own],
      ["edge4", next],
    ] as const) {
      const { renderedEntityIds, selectionData } = renderClusters(edge, { selectedId, zoom: 9.4 });

      expect(renderedEntityIds.has(selectedId), selectedId).toBe(false);
      expect(selectionData?.entity.position, selectedId).toEqual(holder);
    }
  });

  describe("as a part of a collapsed assembly", () => {
    const child: EntityData = {
      id: "child.cam",
      position: { lat: 61.36, lng: 9.23 },
      symbol: "SFGPUSR---",
      affiliation: "blue",
      assemblyParentId: "root",
      coverageEntityIds: ["child.cone"],
    };

    it("opens the assembly once a build draws the root as a marker", () => {
      const map = createRules();
      const entities = [...cams, child, root, ...trucks];

      const zoomedOut = map.render(entities, { selectedId: "child.cam", zoom: 9.4 });

      expect(zoomedOut.renderedEntityIds.has("root")).toBe(false);
      expect(map.onExpand).not.toHaveBeenCalled();

      map.render(entities, { selectedId: "child.cam" });

      expect(map.onExpand.mock.calls).toEqual([["root"]]);
    });

    it("leaves an assembly that is already open alone", () => {
      const map = createRules();

      const { renderedEntityIds, coverageEntities } = map.render([root, child, ...trucks], {
        selectedId: "child.cam",
        openAssemblyId: "root",
      });

      expect(map.onExpand).not.toHaveBeenCalled();
      expect(renderedEntityIds.has("child.cam")).toBe(true);
      expect(ids(coverageEntities)).toEqual(["child.cam"]);
    });

    it("opens nothing with clustering off", () => {
      const map = createRules();

      map.render([root, child, ...trucks], { selectedId: "child.cam", clusteringEnabled: false });

      expect(map.onExpand).not.toHaveBeenCalled();
    });
  });

  it("frames the cluster holding the root of its collapsed assembly", () => {
    const child: EntityData = {
      id: "child.cam",
      position: { lat: 61.36, lng: 9.23 },
      symbol: "SFGPUSR---",
      affiliation: "blue",
      assemblyParentId: "root",
    };

    // the root comes after the cams, so it is not the point its cluster grows from
    const entities = [...cams, child, root, ...trucks];

    const { renderedEntityIds, selectionData } = renderClusters(entities, {
      selectedId: "child.cam",
      zoom: 9.4,
    });

    expect(renderedEntityIds.has("child.cam")).toBe(false);
    expect(selectionData?.entity.position).toEqual(clusterAround(entities, 9.4, root));
  });

  it("keeps its frame on itself when it is filtered out", () => {
    const hostileCam: EntityData = {
      id: "hostile.cam",
      label: "Hostile Cam",
      position: { lat: 61.33, lng: 9.31 },
      symbol: "SHGPUSR---",
      affiliation: "red",
      coverageEntityIds: ["hostile.cone"],
    };

    const { labelData, coverageEntities, selectionData } = renderClusters(
      [...cams, ...trucks, hostileCam],
      { selectedId: "hostile.cam", tracks: { red: false }, zoom: 9.4 },
    );

    expect(selectionData?.entity.position).toEqual(hostileCam.position);
    expect(ids(labelData)).toContain("hostile.cam");
    expect(ids(coverageEntities)).toEqual(["hostile.cam"]);
  });

  it("draws a detection's marker while detections are hidden", () => {
    const sighting: EntityData = {
      id: "sighting",
      position: { lat: 61.29, lng: 9.47 },
      symbol: "SHGPEVC---",
      affiliation: "red",
      isDetection: true,
      shape: {
        type: "polyline",
        points: [
          { lat: 61.26, lng: 9.41 },
          { lat: 61.29, lng: 9.47 },
        ],
      },
    };

    const { renderedEntityIds, selectionData } = renderClusters([...cams, ...trucks, sighting], {
      selectedId: "sighting",
      detectionsVisible: false,
      zoom: 9.4,
    });

    expect(renderedEntityIds.has("sighting")).toBe(true);
    expect(selectionData?.entity.position).toEqual(sighting.position);
  });
});
