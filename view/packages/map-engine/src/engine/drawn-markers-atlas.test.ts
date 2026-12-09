import ms from "milsymbol";
import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";

import { ICON_SIZE } from "../constants";
import type { EntityData } from "../types";
import { renderMarkers } from "./drawn-markers-fixture";

const CLUSTER_SYMBOL_SIZE = 44;

type Marker = { entity: EntityData; size: number; overflow?: { height: number } };

type Cluster = { symbol?: string; size?: number; pixelOffset: [number, number] };

function overflowingSymbols(): string[] {
  const sidcs: string[] = [];

  for (const affiliation of ["F", "H", "N", "U", "A", "S"]) {
    for (const dimension of ["A", "G", "S", "U", "P", "F"]) {
      for (const status of ["P", "A"]) {
        for (const modifier of ["--", "A-", "B-", "C-", "D-", "E-", "F-", "G-", "H-", "AB", "CD"]) {
          sidcs.push(`S${affiliation}${dimension}${status}------${modifier}---`);
        }
      }
    }
  }

  return sidcs;
}

const dims = (sidc: string, size: number) => {
  const symbol = new ms.Symbol(sidc, { size });

  return { ...symbol.getSize(), anchor: symbol.getAnchor() };
};

const singles: EntityData[] = overflowingSymbols().map((symbol, i) => ({
  id: `unit.${i}`,
  label: `Unit ${i}`,
  position: { lat: 58.3 + i * 0.011, lng: 6.7 + i * 0.017 },
  symbol,
  affiliation: "blue",
}));

const render = (entities: EntityData[], zoom: number, selectedId: string | null = null) =>
  renderMarkers(entities, { zoom, selectedId });

function layerData<T>(result: ReturnType<typeof render>, id: string): T[] {
  // SAFETY: each test names the row type the layer with that id is built from
  return (result.layers.find((layer) => layer.id === id)?.props.data as T[] | undefined) ?? [];
}

beforeAll(() => {
  vi.spyOn(console, "warn").mockImplementation(() => {});
  const ctx = { clearRect() {}, drawImage() {}, getImageData: () => ({ data: [] }) };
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

describe("marker sizes from the symbol atlas", () => {
  it("size every marker from its own symbol, in the atlas and past it", () => {
    render(singles, 17);
    const result = render(singles, 17);
    const inAtlas = layerData<Marker>(result, "entities");
    const overflow = layerData<Marker>(result, "entities-overflow");

    expect(inAtlas.length).toBeGreaterThan(100);
    expect(overflow.length).toBeGreaterThan(100);
    expect(inAtlas.length + overflow.length).toBe(singles.length);

    for (const marker of [...inAtlas, ...overflow]) {
      const { width, height } = dims(marker.entity.symbol!, ICON_SIZE);
      const label = result.labelData.find((l) => l.id === marker.entity.id);

      expect(marker.size, marker.entity.symbol).toBeCloseTo(
        ICON_SIZE * Math.sqrt(height / width),
        6,
      );
      expect(label?.offsetY, marker.entity.symbol).toBeCloseTo(height, 6);
    }
  });

  it("frame a selected marker from its own symbol, in the atlas and past it", () => {
    const first = render(singles, 17);
    const placed = layerData<Marker>(first, "entities");
    const atlasId = placed[Math.floor(placed.length / 2)]!.entity.id;
    const overflowId = layerData<Marker>(first, "entities-overflow")[0]!.entity.id;

    for (const id of [atlasId, overflowId]) {
      const { selectionData } = render(singles, 17, id);
      const { width, height, anchor } = dims(singles.find((e) => e.id === id)!.symbol!, ICON_SIZE);
      const renderedW = ICON_SIZE * Math.sqrt(width / height);
      const renderedH = ICON_SIZE * Math.sqrt(height / width);

      expect(selectionData?.entity.id).toBe(id);
      expect(selectionData?.sizePixels).toBeCloseTo(Math.max(renderedW, renderedH), 6);
      expect(selectionData?.offsetX).toBeCloseTo(renderedW / 2 - (anchor.x / width) * renderedW, 6);
      expect(selectionData?.offsetY).toBeCloseTo(
        renderedH / 2 - (anchor.y / height) * renderedH,
        6,
      );
    }
  });

  it("frame a selected part on its collapsed assembly's marker", () => {
    const root: EntityData = {
      id: "company",
      position: { lat: 67.28, lng: 14.4 },
      symbol: singles[0]!.symbol,
      affiliation: "blue",
    };

    const part: EntityData = {
      id: "company.hq",
      position: { lat: 67.31, lng: 14.47 },
      symbol: "SFGPUCI---A----",
      affiliation: "blue",
      assemblyParentId: "company",
    };

    const result = render([...singles, root, part], 17, part.id);
    const { selectionData } = result;
    const { width, height } = dims(root.symbol!, ICON_SIZE);

    expect(layerData<Marker>(result, "entities").some((m) => m.entity.id === root.id)).toBe(true);
    expect(width).not.toBeCloseTo(height, 1);
    const renderedW = ICON_SIZE * Math.sqrt(width / height);
    const renderedH = ICON_SIZE * Math.sqrt(height / width);

    expect(selectionData?.entity.id).toBe(part.id);
    expect(selectionData?.entity.position).toEqual(root.position);
    expect(selectionData?.sizePixels).toBeCloseTo(Math.max(renderedW, renderedH), 6);
  });

  it("size a symbol cluster and its selection frame from the cluster symbol", () => {
    const sidc = "SFGPUCI---A----";

    const group = (prefix: string, symbol: string, lat: number): EntityData[] =>
      [0, 1, 2, 3].map((i) => ({
        id: `${prefix}.${i}`,
        position: { lat: lat + i * 0.0003, lng: 18.95 + i * 0.0005 },
        symbol,
        affiliation: "blue",
      }));

    const hostile = group("hostile", "SHGPUCA---", 69.4);
    const platoon = group("platoon", sidc, 69.65);

    render(hostile, 14);
    const result = render([...hostile, ...platoon], 14, "platoon.2");
    const cluster = layerData<Cluster>(result, "symbol-clusters").find((c) => c.symbol === sidc);
    const { width, height, anchor } = dims(sidc, CLUSTER_SYMBOL_SIZE);
    const renderedW = CLUSTER_SYMBOL_SIZE * Math.sqrt(width / height);
    const renderedH = CLUSTER_SYMBOL_SIZE * Math.sqrt(height / width);

    expect(width).not.toBeCloseTo(height, 1);
    expect(cluster?.symbol).toBe(sidc);
    expect(cluster?.size).toBeCloseTo(renderedH, 6);
    expect(cluster?.pixelOffset[0]).toBeCloseTo(width / 2 - 4, 6);
    expect(cluster?.pixelOffset[1]).toBeCloseTo(-(height / 2) + 4, 6);
    expect(result.selectionData?.sizePixels).toBeCloseTo(Math.max(renderedW, renderedH), 6);
    expect(result.selectionData?.offsetX).toBeCloseTo(
      renderedW / 2 - (anchor.x / width) * renderedW,
      6,
    );
  });

  it("frame a selected unit on its cluster when the cluster symbol is past the atlas", () => {
    type ClusterAt = Cluster & { lat: number; lng: number };

    const groups: EntityData[] = overflowingSymbols().flatMap((symbol, g) =>
      [0, 1, 2, 3].map((i) => ({
        id: `group${g}.${i}`,
        position: {
          lat: 52.1 + (g % 30) * 0.1 + i * 0.0003,
          lng: 9.3 + Math.floor(g / 30) * 0.1 + i * 0.0005,
        },
        symbol,
        affiliation: "blue",
      })),
    );

    render(groups, 14);

    const overflowSymbol = layerData<ClusterAt>(render(groups, 14), "symbol-clusters-overflow")
      .map((c) => c.symbol!)
      .find((symbol) => {
        const { width, height, anchor } = dims(symbol, CLUSTER_SYMBOL_SIZE);

        return Math.abs(width - height) > 1 && Math.abs(anchor.x - width / 2) > 1;
      })!;

    const selectedId = groups.find((e) => e.symbol === overflowSymbol)!.id;

    const result = render(groups, 14, selectedId);

    const cluster = layerData<ClusterAt>(result, "symbol-clusters-overflow").find(
      (c) => c.symbol === overflowSymbol,
    );

    const { width, height, anchor } = dims(overflowSymbol, CLUSTER_SYMBOL_SIZE);
    const renderedW = CLUSTER_SYMBOL_SIZE * Math.sqrt(width / height);
    const renderedH = CLUSTER_SYMBOL_SIZE * Math.sqrt(height / width);

    expect(cluster).toBeDefined();
    expect(result.selectionData?.entity.id).toBe(selectedId);
    expect(result.selectionData?.entity.position).toEqual({ lat: cluster!.lat, lng: cluster!.lng });
    expect(result.selectionData?.sizePixels).toBeCloseTo(Math.max(renderedW, renderedH), 6);
    expect(result.selectionData?.offsetX).toBeCloseTo(
      renderedW / 2 - (anchor.x / width) * renderedW,
      6,
    );
    expect(result.selectionData?.offsetY).toBeCloseTo(
      renderedH / 2 - (anchor.y / height) * renderedH,
      6,
    );
  });
});
