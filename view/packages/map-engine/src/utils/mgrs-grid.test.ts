import { WebMercatorViewport } from "@deck.gl/core";
import { Hemisphere, Point } from "@ngageoint/grid-js";
import { Grid, GridLine, GridType, GridZones, UTM } from "@ngageoint/mgrs-js";
import { MercatorCoordinate } from "maplibre-gl";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { createMgrsGridLayers } from "../layers/mgrs-grid-layer";
import {
  buildMgrsGrid,
  gridCurveTolerance,
  type MgrsGridGeometry,
  sampleGridCurve,
  snapToMetricLine,
  squareReference,
  updateMgrsGridBounds,
  type ViewportBounds,
} from "./mgrs-grid";
import { buildMgrsGridLabels } from "./mgrs-grid-labels";

const NORWAY = { west: 2.3, south: 59.3, east: 5.1, north: 61.2 };
const SVALBARD = { west: 7.1, south: 76.9, east: 10.7, north: 79.2 };

function labelsInView(geometry: MgrsGridGeometry, viewport: WebMercatorViewport) {
  const [west, south, east, north] = viewport.getBounds();

  return buildMgrsGridLabels(
    geometry,
    { west, south, east, north },
    {
      width: viewport.width,
      height: viewport.height,
      project: (position) => viewport.project(position),
      unproject: (position) => viewport.unproject(position),
      insets: [],
    },
  );
}

describe("grid zoom limits", () => {
  it.each([-2, -0.002820539520369647])(
    "keeps the world grid at negative camera zoom %s",
    (zoom) => {
      const viewport = new WebMercatorViewport({
        width: 887,
        height: 511,
        longitude: 12,
        latitude: 23,
        zoom,
      });

      const [west, south, east, north] = viewport.getBounds();
      const bounds = { west, south, east, north };
      const buffered = updateMgrsGridBounds(bounds);
      const geometry = buildMgrsGrid(buffered, zoom, bounds);

      expect(geometry.zoneLines.length).toBeGreaterThan(0);
      expect(geometry.cells).toHaveLength(0);
      expect(geometry.zones).toHaveLength(0);
      expect(geometry).toEqual(buildMgrsGrid(buffered, 0, bounds));
      expect(geometry.zoneLines.flat(2).every(Number.isFinite)).toBe(true);
    },
  );

  it.each([14, 17])("keeps only 100 m grid lines at zoom %s", (zoom) => {
    const bounds = { west: 7.27436, south: 77.89229, east: 7.27442, north: 77.89232 };
    const geometry = buildMgrsGrid(bounds, zoom);

    expect(geometry.cells.map((cell) => cell.precision)).toEqual([GridType.HUNDRED_METER]);
    expect(geometry.cells[0]!.lines.length).toBeGreaterThan(0);
    expect(
      geometry.cells[0]!.lines.some(({ path }) =>
        path.every(
          ([lng, lat]) => Math.abs(UTM.from(Point.degrees(lng, lat)).getEasting() - 600_000) < 0.05,
        ),
      ),
    ).toBe(true);
  });
});

describe("grid spacing", () => {
  function groundViewport(widthMeters: number, heightMeters: number): ViewportBounds {
    const halfLatitude = heightMeters / 2 / 111_200;
    const halfLongitude = widthMeters / 2 / (111_320 * Math.cos((61.3 * Math.PI) / 180));

    return {
      west: 9.7 - halfLongitude,
      south: 61.3 - halfLatitude,
      east: 9.7 + halfLongitude,
      north: 61.3 + halfLatitude,
    };
  }

  it.each([
    { width: 20_000, height: 3_000, precision: 1000 },
    { width: 3_000, height: 20_000, precision: 1000 },
    { width: 900, height: 300, precision: 100 },
    { width: 50, height: 80, precision: 100 },
    { width: 30_000, height: 8_000, precision: 10_000 },
    { width: 120_000, height: 200_000, precision: 100_000 },
  ])(
    "draws the finest grid with at most 5.25 squares across a $width x $height m viewport",
    ({ width, height, precision }) => {
      const geometry = buildMgrsGrid(groundViewport(width, height), 10);

      expect(new Set(geometry.cells.map((cell) => cell.precision))).toEqual(new Set([precision]));
    },
  );
});

describe("grid failure isolation", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it.each(["lookup", "lines"] as const)(
    "reports a throwing library %s and discards the whole grid",
    (failure) => {
      const bounds = updateMgrsGridBounds(NORWAY);
      const error = new Error("Grid dependency failed");
      const log = vi.spyOn(console, "error").mockImplementation(() => {});
      const getLines = Grid.prototype.getLinesFromBounds;

      const throwing =
        failure === "lookup"
          ? vi.spyOn(GridZones, "getGridRange").mockImplementation(() => {
              throw error;
            })
          : vi
              .spyOn(Grid.prototype, "getLinesFromBounds")
              .mockImplementationOnce(getLines)
              .mockImplementation(() => {
                throw error;
              });

      const geometry = buildMgrsGrid(bounds, 7, NORWAY);

      expect(throwing).toHaveBeenCalled();

      if (failure === "lines") expect(throwing.mock.calls.length).toBeGreaterThan(1);
      expect(geometry).toEqual({ zones: [], zoneLines: [], cells: [] });
      expect(log).toHaveBeenCalledExactlyOnceWith(
        "[MgrsGrid] Failed to build grid:",
        { bounds, zoom: 7, viewport: NORWAY },
        error,
      );

      throwing.mockRestore();
      const recovered = buildMgrsGrid(bounds, 7, NORWAY);
      expect(recovered.zoneLines.length).toBeGreaterThan(0);
      expect(recovered.cells.length).toBeGreaterThan(0);
      expect(log).toHaveBeenCalledTimes(1);
    },
  );
});

describe("sampling guards", () => {
  const start = Point.degrees(7.24, 77.88);
  const end = Point.degrees(7.31, 77.91);
  const line = GridLine.lineFromPoints(start, end, GridType.HUNDRED_METER);
  const bounds = { west: 7.27, south: 77.89, east: 7.29, north: 77.9 };

  beforeEach(() => {
    vi.spyOn(Grid.prototype, "getLinesFromBounds").mockImplementation(function (this: Grid) {
      if (this.getType() === GridType.HUNDRED_METER) {
        return [line];
      }

      return [];
    });
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it.each([
    [NaN, 77.89],
    [7.25, Infinity],
  ])("discards a curve with an invalid sample at (%s, %s)", (lng, lat) => {
    const point = vi.spyOn(UTM, "point").mockReturnValue(Point.degrees(lng, lat));

    const data = buildMgrsGrid(bounds, 16);

    expect(point).toHaveBeenCalled();
    expect(data.cells).toHaveLength(1);
    expect(data.cells[0]!.lines).toEqual([]);
  });

  it("discards a curve rather than exceeding its error budget at the subdivision limit", () => {
    const originalPoint = UTM.point;
    let evaluations = 0;

    vi.spyOn(UTM, "point").mockImplementation((zone, hemisphere, easting, northing) => {
      evaluations++;
      expect(evaluations).toBeLessThanOrEqual(4 * 2 ** 8 + 1);

      const point = originalPoint(zone, hemisphere, easting, northing);
      const latitude = point.getLatitude() + 0.01 * Math.sin(northing);

      return Point.degrees(point.getLongitude(), latitude);
    });

    const data = buildMgrsGrid(bounds, 16);
    const paths = data.cells.flatMap((cell) => cell.lines);

    expect(evaluations).toBeGreaterThan(0);
    expect(paths).toHaveLength(0);
  });
});

describe("grid bounds", () => {
  it("reuses the padded bounds until the viewport crosses an edge, including at wrapped longitudes", () => {
    const cached = updateMgrsGridBounds(NORWAY);

    expect(cached.west).toBeLessThan(NORWAY.west);
    expect(cached.north).toBeGreaterThan(NORWAY.north);
    expect(updateMgrsGridBounds(cached, cached)).toBe(cached);
    expect(updateMgrsGridBounds({ west: 2.5, south: 59.4, east: 5.3, north: 61.3 }, cached)).toBe(
      cached,
    );
    expect(
      updateMgrsGridBounds({ ...NORWAY, west: NORWAY.west - 360, east: NORWAY.east - 360 }, cached),
    ).toBe(cached);

    for (const viewport of [
      { ...NORWAY, west: cached.west - 0.1 },
      { ...NORWAY, south: cached.south - 0.2 },
      { ...NORWAY, east: cached.east + 0.3 },
      { ...NORWAY, north: cached.north + 0.4 },
    ]) {
      const refreshed = updateMgrsGridBounds(viewport, cached);

      expect(refreshed.west).toBeLessThan(viewport.west);
      expect(refreshed.south).toBeLessThan(viewport.south);
      expect(refreshed.east).toBeGreaterThan(viewport.east);
      expect(refreshed.north).toBeGreaterThan(viewport.north);
    }
  });

  it("keeps low-zoom finer lines when a pan within the buffer takes zone edges off screen", () => {
    const initial = { west: 13.8, south: 49.9, east: 19.2, north: 54.1 };
    const cached = updateMgrsGridBounds(initial);
    const geometry = buildMgrsGrid(cached, 4, initial);

    const panned = { west: 12.5, south: 50, east: 17.9, north: 54.2 };
    expect(updateMgrsGridBounds(panned, cached)).toBe(cached);

    const southwest = MercatorCoordinate.fromLngLat([panned.west, panned.south]);
    const northeast = MercatorCoordinate.fromLngLat([panned.east, panned.north]);

    const center = new MercatorCoordinate(
      (southwest.x + northeast.x) / 2,
      (southwest.y + northeast.y) / 2,
    ).toLngLat();

    const viewport = new WebMercatorViewport({
      longitude: center.lng,
      latitude: center.lat,
      zoom: 4,
      width: (northeast.x - southwest.x) * 512 * 2 ** 4,
      height: (southwest.y - northeast.y) * 512 * 2 ** 4,
    });

    const labels = labelsInView(geometry, viewport);

    expect(labels.filter((label) => label.placement !== "zone").length).toBeGreaterThan(0);
  });
});

describe("curve sampling tolerance", () => {
  const edge = (fraction: number): [number, number] => {
    const point = UTM.point(33, Hemisphere.NORTH, 500_000 + fraction * 100_000, 8_600_000);

    return [point.getLongitude(), point.getLatitude()];
  };

  it("samples identically wherever the tolerance is equal", () => {
    const zooms = [3.01, 3.5, 3.99, 7.01, 7.5, 7.99, 12.01, 12.5, 12.99];
    const byTolerance = new Map<number, string>();

    for (const zoom of zooms) {
      const tolerance = gridCurveTolerance(zoom);
      const sampled = JSON.stringify(sampleGridCurve(edge, zoom));
      const seen = byTolerance.get(tolerance);

      if (seen === undefined) {
        byTolerance.set(tolerance, sampled);
        continue;
      }

      expect(sampled, `zoom ${zoom} at tolerance ${tolerance}`).toBe(seen);
    }

    expect(byTolerance.size).toBeGreaterThan(1);
  });

  it("tightens the tolerance as zoom increases", () => {
    expect(gridCurveTolerance(7)).toBeLessThan(gridCurveTolerance(3));
    expect(gridCurveTolerance(12)).toBeLessThan(gridCurveTolerance(7));
  });
});

describe("zone boundary strokes", () => {
  it.each([
    {
      name: "Norway row",
      bounds: { west: -1, south: 54.5, east: 13, north: 57.5 },
      band: 56,
      probes: [1.4, 4.2, 7.9, 10.6],
    },
    {
      name: "Svalbard row",
      bounds: { west: 2, south: 70.5, east: 14, north: 73.5 },
      band: 72,
      probes: [2.7, 5.3, 8.1, 11.8],
    },
  ])("draws the $name band edge once along its whole length", ({ bounds, band, probes }) => {
    const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), 5, bounds);

    const edge = geometry.zoneLines.filter(
      ([a, b]) => a![1] === band && b![1] === band && a![1] === b![1],
    );

    expect(edge.length).toBeGreaterThan(0);

    for (const longitude of probes) {
      const covering = edge.filter(
        ([a, b]) => Math.min(a![0], b![0]) < longitude && Math.max(a![0], b![0]) > longitude,
      );

      expect(covering.length, `longitude ${longitude} on the ${band} degree edge`).toBe(1);
    }
  });
});

describe("boundary square references", () => {
  it("names the square a southern zone's equator edge sits inside", () => {
    const bounds = { west: 14.2, south: -1.4, east: 20.8, north: 1.4 };
    const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), 6, bounds);
    const southern = geometry.zones.find((zone) => zone.name === "33M")!;

    expect(southern.bounds[3]).toBe(0);
    const inside = squareReference(southern, [13, -0.1], [0, 0]);

    expect(squareReference(southern, [13, 0], [0, 1])).toBe(inside);
    expect(squareReference(southern, [13, 0], [0, 0])).not.toBe(inside);
  });
});

describe("metric line snapping", () => {
  it("snaps a position just south of a northern zone's equator edge onto the equator", () => {
    const bounds = { west: -67.4, south: -0.6, east: -65.8, north: 0.6 };
    const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), 7, bounds);
    const cell = geometry.cells.find((candidate) => candidate.zone.name === "20N")!;
    const line = cell.lines.find((candidate) => candidate.axis === "easting")!;
    const [longitude] = line.path[0]!;

    expect(cell.zone.bounds[1]).toBe(0);

    const snapped = snapToMetricLine(
      { ...line, zone: cell.zone, precision: cell.precision, paths: [line.path] },
      [longitude, -2.3e-13],
    );

    expect(snapped[1]).toBeCloseTo(0, 9);
    expect(snapped[0]).toBeCloseTo(longitude, 1);
  });
});

describe("grid zones", () => {
  it("gives each layer a distinct id when two cell levels share a zone and world copy", () => {
    const coarse = buildMgrsGrid({ west: 8.6, south: 47.2, east: 8.8, north: 47.4 }, 11);
    const fine = buildMgrsGrid({ west: 8.69, south: 47.29, east: 8.71, north: 47.31 }, 11);
    const geometry = { ...coarse, cells: [...fine.cells, ...coarse.cells] };
    expect(geometry.cells.map((cell) => cell.precision)).toEqual([1000, 10000]);
    const layers = createMgrsGridLayers({ data: geometry });
    expect(layers).toHaveLength(6);
    expect(new Set(layers.map((layer) => layer.id)).size).toBe(layers.length);
  });

  it.each([
    {
      latitude: 10,
      sparse: { 17.9: { 317: [1, 1], 1000: [3, 3] }, 20.9: { 317: [0, 0], 1000: [0, 0] } },
    },
    {
      latitude: 47.3,
      sparse: { 17.9: { 317: [1, 0], 1000: [2, 2] }, 20.9: { 317: [0, 0], 1000: [0, 0] } },
    },
    {
      latitude: 70,
      sparse: { 17.9: { 317: [0, 1], 1000: [2, 1] }, 20.9: { 317: [0, 1], 1000: [0, 1] } },
    },
  ])(
    "keeps axes stable through pane resizing, allowing sparse 100 m crossings at $latitude degrees",
    ({ latitude, sparse }) => {
      for (const zoom of [8.9, 11.9, 14.9, 17.9, 20.9] as const) {
        for (const width of [317, 1000] as const) {
          let cached: ViewportBounds | null = null;
          let geometry: MgrsGridGeometry | null = null;
          let previous: number[] | null = null;
          let initialAxes: number[] | null = null;

          for (const delta of [0, 6, 0]) {
            const viewport = new WebMercatorViewport({
              width: width + delta,
              height: (width === 317 ? 327 : 834) + delta,
              longitude: 8.7,
              latitude,
              zoom: zoom + delta / 1000,
            });

            const [west, south, east, north] = viewport.getBounds();
            const bounds = { west, south, east, north };
            const expanded = updateMgrsGridBounds(bounds, cached);

            if (!geometry || expanded !== cached) {
              geometry = buildMgrsGrid(expanded, viewport.zoom, bounds);
            }

            cached = expanded;
            expect(new Set(geometry.cells.map((cell) => cell.precision)).size).toBe(1);

            const labels = labelsInView(geometry, viewport);

            const axes = ["easting", "northing"].map(
              (axis) => labels.filter((label) => "axis" in label && label.axis === axis).length,
            );

            if (zoom === 17.9 || zoom === 20.9) {
              expect(new Set(geometry.cells.map((cell) => cell.precision))).toEqual(new Set([100]));
              expect(axes).toEqual(sparse[zoom][width]);
            } else {
              expect(Math.max(...axes), `zoom ${zoom}, width ${width}`).toBeLessThanOrEqual(8);
            }

            if (previous) {
              for (const [index, count] of axes.entries()) {
                expect(Math.abs(count - previous[index]!)).toBeLessThanOrEqual(1);
              }
            }

            initialAxes ??= axes;

            if (delta === 0) expect(axes).toEqual(initialAxes);
            previous = axes;
          }
        }
      }
    },
  );

  it.each([
    { name: "Norway", bounds: NORWAY, west: "31V:0:100000", east: "32V:0:100000", seam: 3 },
    { name: "Svalbard", bounds: SVALBARD, west: "31X:0:100000", east: "33X:0:100000", seam: 9 },
  ])("draws the $name seam once and clips cells to their zones", ({ bounds, west, east, seam }) => {
    const data = buildMgrsGrid(bounds, 7);
    expect(data.cells.map((cell) => cell.id)).toEqual([west, east]);
    const western = data.cells[0]!;
    const eastern = data.cells[1]!;
    expect(western.bounds[2]).toBe(seam);
    expect(eastern.bounds[0]).toBe(seam);
    const seamLines = data.zoneLines.filter((path) => path.every(([lng]) => lng === seam));
    expect(seamLines).toHaveLength(1);

    const layers = createMgrsGridLayers({ data });
    expect(layers).toHaveLength(6);
    expect(layers[1]!.props).toMatchObject({
      clipBounds: western.bounds,
      clipByInstance: false,
      pickable: false,
    });
    expect(layers[2]!.props).toMatchObject({ clipBounds: eastern.bounds, clipByInstance: false });
    expect(layers[1]!.props.extensions).toHaveLength(1);
    expect(layers.every((layer) => layer.props.pickable === false)).toBe(true);
  });

  it.each([
    { width: 240, longitude: 15, latitude: 52 },
    { width: 360, longitude: 16, latitude: 77.9 },
  ])("keeps visible lines while zooming out in a $width px pane at $latitude degrees", (view) => {
    for (let step = 0; step <= 20; step++) {
      const zoom = Math.max(0, 4.99 - step / 4);
      const viewport = new WebMercatorViewport({ ...view, height: 300, zoom });
      const [west, south, east, north] = viewport.getBounds();
      const geometry = buildMgrsGrid({ west, south, east, north }, zoom);

      const paths = [
        ...geometry.zoneLines,
        ...geometry.cells.flatMap((cell) => cell.lines.map((line) => line.path)),
      ];

      const visible = paths.filter((path) => {
        const a = viewport.project(path[0]!);
        const b = viewport.project(path[1]!);

        let start = 0;
        let end = 1;

        for (const [from, to, limit] of [
          [a[0]!, b[0]!, view.width],
          [a[1]!, b[1]!, 300],
        ] as const) {
          const delta = to - from;

          if (delta === 0) {
            if (from < 0 || from > limit) return false;
          } else {
            const entry = -from / delta;
            const exit = (limit - from) / delta;
            start = Math.max(start, Math.min(entry, exit));
            end = Math.min(end, Math.max(entry, exit));
          }
        }

        return start < end;
      });

      expect(visible.length, `zoom ${zoom}`).toBeGreaterThan(0);
    }
  });

  it("builds one grid per integer zoom and changes it where the library's grid levels change", () => {
    expect(buildMgrsGrid(NORWAY, 4).cells).toHaveLength(0);
    expect(buildMgrsGrid(NORWAY, 4.9).cells).toHaveLength(0);
    const data = buildMgrsGrid(NORWAY, 5);
    expect(data.cells).toHaveLength(2);
    expect(buildMgrsGrid(NORWAY, 5.9)).toEqual(data);
    const finer = buildMgrsGrid(NORWAY, 9);
    expect(finer).not.toEqual(data);
    expect(buildMgrsGrid(NORWAY, 9.9)).toEqual(finer);
  });

  it("rebuilds the same grid after another viewport reads the library's grids at that zoom", () => {
    const first = buildMgrsGrid(NORWAY, 7);
    const other = buildMgrsGrid(SVALBARD, 7);
    expect(other.cells.map((cell) => cell.id)).toEqual(["31X:0:100000", "33X:0:100000"]);
    expect(buildMgrsGrid(NORWAY, 7)).toEqual(first);
    const expanded = buildMgrsGrid({ ...NORWAY, east: 13.7 }, 7);
    expect(expanded.cells.map((cell) => cell.id)).toEqual([
      "31V:0:100000",
      "32V:0:100000",
      "33V:0:100000",
    ]);
  });

  it("draws adjacent world copies across the antimeridian", () => {
    const data = buildMgrsGrid({ west: 178.3, south: -18.7, east: 182.1, north: -16.3 }, 7);
    expect(data.cells.map((cell) => cell.id)).toEqual(["60K:0:100000", "1K:1:100000"]);
    const eastern = data.cells[1]!;
    expect(eastern.bounds).toEqual([180, -24, 186, -16]);
    expect(
      Math.min(...eastern.lines.flatMap(({ path }) => path.map(([lng]) => lng))),
    ).toBeGreaterThan(179);
    expect(new Set(data.zoneLines.flat().map(([lng]) => lng))).toEqual(new Set([174, 180, 186]));
  });

  it("omits polar viewports and stops zone clipping at the supported limits", () => {
    expect(buildMgrsGrid({ west: 7.1, south: 84.1, east: 10.7, north: 85.2 }, 7)).toEqual({
      zones: [],
      zoneLines: [],
      cells: [],
    });
    expect(buildMgrsGrid({ west: 7.1, south: -85.2, east: 10.7, north: -80.1 }, 7)).toEqual({
      zones: [],
      zoneLines: [],
      cells: [],
    });
    const north = buildMgrsGrid({ ...SVALBARD, north: 85.2 }, 7);
    expect(Math.max(...north.cells.map((cell) => cell.bounds[3]))).toBe(84);
    expect(north.cells.length).toBeGreaterThan(0);
  });
});
