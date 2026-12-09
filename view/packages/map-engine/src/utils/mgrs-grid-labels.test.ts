import {
  type Accessor,
  type AccessorContext,
  type LayerDataSource,
  WebMercatorViewport,
} from "@deck.gl/core";
import { Hemisphere, Point } from "@ngageoint/grid-js";
import { MGRS, UTM } from "@ngageoint/mgrs-js";
import { MercatorCoordinate } from "maplibre-gl";
import { beforeAll, describe, expect, it, vi } from "vitest";

import { createMgrsGridLabelLayers, MgrsGridLabelLayer } from "../layers/mgrs-grid-label-layer";
import { THEMES } from "../layers/path-theme";
import type { BaseLayer, MapInset } from "../types";
import { drawnLabelBox, type DrawnLabelStyle } from "./drawn-label-box.test-support";
import { clipLabelSegment, type LabelBox } from "./label-box";
import {
  buildMgrsGrid,
  GRID_ERROR_PX,
  updateMgrsGridBounds,
  type ViewportBounds,
} from "./mgrs-grid";
import { mgrsTextWidth } from "./mgrs-grid-font";
import { resetSquareDistributions } from "./mgrs-grid-label-candidates";
import * as gridLabels from "./mgrs-grid-label-style";
import * as gridLabelBuilder from "./mgrs-grid-labels";

const DETAIL = { west: 7.267, east: 7.281, south: 77.8908, north: 77.8938 };
const WIDE = { west: -1.7, east: 13.1, south: 54.3, north: 65.2 };

const LABEL_VIEWS = [83, 70.3, 52, 21, 0, -34].flatMap((latitude) =>
  [10.7, 12].flatMap((longitude) =>
    [
      [1117, 811],
      [317, 463],
    ].flatMap(([width, height]) =>
      [4.999, 5, 6, 7, 7.999, 8, 9, 10, 10.999, 11, 12, 13, 13.999, 14, 15, 16, 17].map((zoom) => ({
        longitude,
        latitude,
        width,
        height,
        zoom,
      })),
    ),
  ),
);

const SOUTHERN_VIEWS = [-0.04, -34.6, -71.9, -79.95].flatMap((latitude) =>
  [12, -58.4].flatMap((longitude) =>
    [5, 8, 11, 14].map((zoom) => ({ longitude, latitude, width: 1117, height: 811, zoom })),
  ),
);

const EXCEPTION_VIEWS = [
  [3.05, 60.95],
  [5.33, 60.39],
  [9.01, 78.23],
  [21, 78.45],
  [179.6, 35.1],
].flatMap(([longitude, latitude]) =>
  [5, 7, 9, 11, 13, 15, 17].map((zoom) => ({
    longitude: longitude!,
    latitude: latitude!,
    width: 1117,
    height: 811,
    zoom,
  })),
);

function viewportForBounds(bounds: ViewportBounds, zoom: number) {
  const sw = MercatorCoordinate.fromLngLat([bounds.west, bounds.south]);
  const ne = MercatorCoordinate.fromLngLat([bounds.east, bounds.north]);
  const center = new MercatorCoordinate((sw.x + ne.x) / 2, (sw.y + ne.y) / 2).toLngLat();

  return new WebMercatorViewport({
    longitude: center.lng,
    latitude: center.lat,
    width: (ne.x - sw.x) * 512 * 2 ** zoom,
    height: (sw.y - ne.y) * 512 * 2 ** zoom,
    zoom,
  });
}

type RenderedLabel = gridLabels.MgrsGridLabel & { drawnText: string; drawn: DrawnLabelStyle };

function renderedLabelBox(label: RenderedLabel, viewport: WebMercatorViewport): LabelBox {
  const screen = viewport.project(label.position);

  return drawnLabelBox(label.drawnText, label.drawn, [screen[0]!, screen[1]!]);
}

function separated(a: LabelBox, b: LabelBox) {
  return (
    a.x + a.halfWidth <= b.x - b.halfWidth ||
    b.x + b.halfWidth <= a.x - a.halfWidth ||
    a.y + a.halfHeight <= b.y - b.halfHeight ||
    b.y + b.halfHeight <= a.y - a.halfHeight
  );
}

function drawnReferences(labels: RenderedLabel[]) {
  return labels.flatMap(
    (label) =>
      label.drawnText.replace("\n", " ").match(/\b\d{1,2}[C-HJ-NP-X] [A-HJ-NP-Z]{2}\b/g) ?? [],
  );
}

function drawsLines(geometry: ReturnType<typeof buildMgrsGrid>, viewport: WebMercatorViewport) {
  const [west, south, east, north] = viewport.getBounds();

  return geometry.cells.some((cell) =>
    cell.lines.some(({ path: [a, b] }) => {
      const clip = clipLabelSegment(a!, b!, {
        left: Math.max(west, cell.bounds[0]),
        right: Math.min(east, cell.bounds[2]),
        top: Math.max(south, cell.bounds[1]),
        bottom: Math.min(north, cell.bounds[3]),
      });

      return clip !== null && clip[0] < clip[1];
    }),
  );
}

function accessed<Row, Value extends string | number | ArrayLike<number>>(
  accessor: Accessor<Row, Value>,
  row: Row,
  info: AccessorContext<Row>,
): Value {
  return typeof accessor === "function" ? accessor(row, info) : accessor;
}

function textRows(data: LayerDataSource<gridLabels.MgrsGridLabel>): gridLabels.MgrsGridLabel[] {
  if (!Array.isArray(data)) throw new Error("Expected text rows");

  return data;
}

function render(
  viewport: WebMercatorViewport,
  exactBounds?: ViewportBounds,
  world = 0,
  baseLayer: BaseLayer = "satellite",
  mapInsets: MapInset[] = [],
) {
  const [west, south, east, north] = viewport.getBounds();
  const bounds = exactBounds ?? { west: west + world, south, east: east + world, north };
  const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), viewport.zoom, bounds);

  const layer = new MgrsGridLabelLayer({
    id: "grid",
    geometry,
    bounds,
    baseLayer,
    mapInsets,
  });

  Object.defineProperty(layer, "context", { value: { viewport }, configurable: true });
  const layers = layer.renderLayers();
  const labels: RenderedLabel[] = [];

  for (const { id, props } of layers) {
    if (!props.visible) continue;
    const rows = textRows(props.data);

    for (const [index, row] of rows.entries()) {
      const info = { index, data: rows, target: [] };
      const drawnText = accessed(props.getText, row, info);
      const position = accessed(props.getPosition, row, info);
      const anchor: [number, number] = [position[0], position[1]];
      const drawnOffset = accessed(props.getPixelOffset, row, info);

      const drawn: DrawnLabelStyle = {
        size: accessed(props.getSize, row, info),
        padding: [props.backgroundPadding[0], props.backgroundPadding[1]],
        textAnchor: accessed(props.getTextAnchor, row, info),
        alignmentBaseline: accessed(props.getAlignmentBaseline, row, info),
        pixelOffset: [drawnOffset[0], drawnOffset[1]],
      };

      if ("axis" in row) {
        labels.push({ ...row, position: anchor, drawnText, drawn });
        continue;
      }

      const color = accessed(props.getColor, row, info);

      if (!THEMES[baseLayer].label.every((channel, i) => color[i] === channel)) continue;

      const placement = (["zone", "square", "boundary"] as const).find((kind) =>
        id.endsWith(`:${kind}`),
      );

      if (!placement) throw new Error(`Unexpected identifier layer: ${id}`);
      labels.push({
        zone: drawnText.split(/\s+/)[0]!,
        placement,
        position: anchor,
        text: drawnText,
        prefix: "",
        suffix: "",
        pixelOffset: [drawn.pixelOffset[0], drawn.pixelOffset[1]],
        drawnText,
        drawn,
      });
    }
  }

  return { labels, geometry, layers };
}

function regionNameSources(
  viewport: WebMercatorViewport,
  geometry: ReturnType<typeof buildMgrsGrid>,
  labels: RenderedLabel[],
) {
  const sources = new Map<string, number>();

  for (const region of visibleRegions(geometry)) sources.set(region, 0);

  for (const label of labels) {
    const metrics = gridLabels.mgrsLabelMetrics(label);
    const screen = viewport.project(label.position);

    const [longitude, latitude] = viewport.unproject([
      screen[0]! + metrics.offsetX,
      screen[1]! + metrics.offsetY,
    ]);

    const drawn = new Set(
      label.drawnText.replace("\n", " ").match(/\b\d{1,2}[C-HJ-NP-X]\b/g) ?? [],
    );

    for (const { zone } of geometry.cells) {
      const [west, south, east, north] = zone.bounds;
      const lng = longitude! + zone.longitudeOffset;

      if (!drawn.has(zone.name)) continue;

      if (lng < west || lng > east || latitude! < south || latitude! > north) continue;
      const region = `${zone.name}:${zone.longitudeOffset}`;
      sources.set(region, (sources.get(region) ?? 0) + 1);
    }
  }

  return sources;
}

function visibleRegions(geometry: ReturnType<typeof buildMgrsGrid>) {
  return new Set(geometry.cells.map((cell) => `${cell.zone.name}:${cell.zone.longitudeOffset}`));
}

it("draws at most one full reference per axis, two per axis at a zone junction", () => {
  let checked = 0;

  for (const state of LABEL_VIEWS) {
    const where = JSON.stringify(state);
    const viewport = new WebMercatorViewport(state);
    const { labels, geometry } = render(viewport);
    const references = labels.filter((label) => "axis" in label && label.full);
    const [west, south, east, north] = viewport.getBounds();

    const zones = geometry.zones.filter(
      (zone) =>
        zone.bounds[0] < east &&
        zone.bounds[2] > west &&
        zone.bounds[1] < north &&
        zone.bounds[3] > south,
    );

    let limit = 0;

    if (geometry.cells.length > 0) {
      limit = zones.length > 1 ? 4 : 2;
    }

    expect(references.length, where).toBeLessThanOrEqual(limit);

    for (const axis of ["easting", "northing"] as const) {
      expect(
        references.filter((label) => "axis" in label && label.axis === axis).length,
        `${where}: ${axis}`,
      ).toBeLessThanOrEqual(limit / 2);
    }

    checked += references.length;
  }

  expect(checked).toBeGreaterThan(0);
}, 30_000);

describe("label layout across latitudes, zoom levels and pane sizes", () => {
  let views: {
    state: (typeof LABEL_VIEWS)[number];
    viewport: WebMercatorViewport;
    result: ReturnType<typeof render>;
  }[];

  beforeAll(() => {
    views = LABEL_VIEWS.map((state) => {
      const viewport = new WebMercatorViewport(state);

      return { state, viewport, result: render(viewport) };
    });
  }, 30_000);

  it("an abbreviated edge value renders only its principal digits", () => {
    let checked = 0;

    for (const {
      state,
      result: { labels },
    } of views) {
      for (const label of labels) {
        if (!("axis" in label) || label.full) continue;

        const digits = String((label.value % 100_000) / label.precision).padStart(
          Math.log10(100_000 / label.precision),
          "0",
        );

        const where = `${JSON.stringify(state)}: ${label.zone} ${label.axis} ${label.value}`;

        expect(label.drawnText, where).toBe(digits);
        checked++;
      }
    }

    expect(checked).toBeGreaterThan(0);
  });

  it("keeps rendered label boxes separate", () => {
    let checked = 0;

    for (const {
      state,
      viewport,
      result: { labels },
    } of views) {
      const boxes: LabelBox[] = [];

      for (const label of labels) {
        const box = renderedLabelBox(label, viewport);
        const where = `${JSON.stringify(state)}: ${label.zone} ${label.placement} ${label.text}`;

        for (const other of boxes) expect(separated(box, other), where).toBe(true);
        boxes.push(box);
        checked++;
      }
    }

    expect(checked).toBeGreaterThan(0);
  });

  it("draws each abbreviated edge label at the size its box was measured at", () => {
    let checked = 0;

    for (const {
      state,
      result: { labels, layers },
    } of views) {
      for (const label of labels) {
        if (!("axis" in label) || label.full) continue;

        const where = `${JSON.stringify(state)}: ${label.zone} ${label.axis} ${label.value}`;
        const metrics = gridLabels.mgrsLabelMetrics(label);
        const layer = layers.find((layer) => layer.id.endsWith(`:${label.placement}`))!;
        const text = label.drawnText;
        expect(text, where).toBe(label.text);
        expect(text, where).not.toContain(" ");
        expect(layer.props.getSize, where).toBe(12);
        expect(metrics.halfWidth, where).toBe(mgrsTextWidth(text, 12) / 2 + 4);
        checked++;
      }
    }

    expect(checked).toBeGreaterThan(0);
  });

  it("names the ground under every rendered square and boundary identifier", () => {
    const checked = { square: 0, boundary: 0 };

    const exceptions = EXCEPTION_VIEWS.map((state) => {
      const viewport = new WebMercatorViewport(state);

      return { state, viewport, result: render(viewport) };
    });

    for (const {
      state,
      viewport,
      result: { labels },
    } of [...views, ...exceptions]) {
      for (const label of labels) {
        if (label.placement !== "square" && label.placement !== "boundary") continue;

        const plate = renderedLabelBox(label, viewport);
        const [longitude, latitude] = viewport.unproject([plate.x, plate.y]);
        const ground = MGRS.from(Point.degrees(longitude!, latitude!));
        expect(
          label.drawnText.replace("\n", " "),
          `${label.placement} ${JSON.stringify(state)}`,
        ).toBe(`${ground.getZone()}${ground.getBand()} ${ground.getColumnRowId()}`);
        checked[label.placement]++;
      }
    }

    expect(checked.square).toBeGreaterThan(0);
    expect(checked.boundary).toBeGreaterThan(0);
  });

  it("draws every value on its own line and inside its own zone", () => {
    let checked = 0;

    const southern = SOUTHERN_VIEWS.map((state) => {
      const viewport = new WebMercatorViewport(state);

      return { state, viewport, result: render(viewport) };
    });

    for (const {
      state,
      viewport,
      result: { labels, geometry },
    } of [...views, ...southern]) {
      for (const label of labels) {
        if (!("axis" in label)) continue;

        const where = `${JSON.stringify(state)}: ${label.zone} ${label.axis} ${label.value}`;
        const { zone } = geometry.cells.find((cell) => cell.zone.name === label.zone)!;
        const plate = renderedLabelBox(label, viewport);
        const [lng, lat] = viewport.unproject([plate.x, plate.y]);

        const ground = UTM.from(
          Point.degrees(lng! - zone.longitudeOffset, lat!),
          zone.number,
          zone.hemisphere,
        );

        const easting = label.axis === "easting";
        const across = easting ? ground.getEasting() : ground.getNorthing();
        const along = easting ? ground.getNorthing() : ground.getEasting();

        const [onLine, oneMetreOff] = [label.value, label.value + 1].map((value) => {
          const point = UTM.point(
            zone.number,
            zone.hemisphere,
            easting ? value : along,
            easting ? along : value,
          );

          return viewport.project([
            point.getLongitude() + zone.longitudeOffset,
            point.getLatitude(),
          ]);
        });

        const pixelsPerMetre = Math.hypot(
          oneMetreOff![0]! - onLine![0]!,
          oneMetreOff![1]! - onLine![1]!,
        );

        expect(Math.abs(across - label.value) * pixelsPerMetre, where).toBeLessThanOrEqual(
          GRID_ERROR_PX,
        );

        const southwest = viewport.project([zone.bounds[0], zone.bounds[1]]);
        const northeast = viewport.project([zone.bounds[2], zone.bounds[3]]);
        expect(plate.x - plate.halfWidth, where).toBeGreaterThanOrEqual(southwest[0]! - 1e-6);
        expect(plate.x + plate.halfWidth, where).toBeLessThanOrEqual(northeast[0]! + 1e-6);
        expect(plate.y - plate.halfHeight, where).toBeGreaterThanOrEqual(northeast[1]! - 1e-6);
        expect(plate.y + plate.halfHeight, where).toBeLessThanOrEqual(southwest[1]! + 1e-6);
        checked++;
      }
    }

    expect(checked).toBeGreaterThan(0);
  });

  it("never leaves a view that draws grid lines without a label", () => {
    let checked = 0;

    for (const { state, viewport, result } of views) {
      if (!drawsLines(result.geometry, viewport)) continue;

      expect(result.labels.length, JSON.stringify(state)).toBeGreaterThan(0);
      checked++;
    }

    expect(checked).toBeGreaterThan(0);
  });
});

it.each([5, 16.8])("keeps every drawn plate apart at 10.7, 21, zoom %s", (zoom) => {
  const viewport = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 21,
    zoom,
    width: 1117,
    height: 811,
  });

  const { labels } = render(viewport);
  const plates = labels.map((label) => renderedLabelBox(label, viewport));

  expect(labels.length).toBeGreaterThan(10);

  for (const [index, plate] of plates.entries()) {
    for (const [offset, other] of plates.slice(index + 1).entries()) {
      const second = labels[index + 1 + offset]!;
      expect(separated(plate, other), `${labels[index]!.drawnText} / ${second.drawnText}`).toBe(
        true,
      );
    }
  }
});

it("keeps a stacked square identifier when its visible portion fits the measured box", () => {
  const viewport = new WebMercatorViewport({
    longitude: 12,
    latitude: 0,
    zoom: 8,
    width: 317,
    height: 463,
  });

  const { labels } = render(viewport);
  expect(labels).toContainEqual(expect.objectContaining({ placement: "square", text: "32M\nQE" }));
});

function namedSquares(labels: gridLabels.MgrsGridLabel[]) {
  return labels.flatMap((label) =>
    label.placement === "square" ? [label.text.replace("\n", " ")] : [],
  );
}

function countingDistances(
  labels: RenderedLabel[],
  region: string,
  targets: readonly (readonly [number, number])[],
) {
  const sources = labels.flatMap((label) => {
    const text = label.drawnText.replace("\n", " ");
    const reference = text.match(/\b\d{1,2}[C-HJ-NP-X] [A-HJ-NP-Z]{2}\b/)?.[0];

    // Explicit digits keep the cell origin instead of clipping a bare reference to its band.
    return label.zone === region && reference
      ? [MGRS.parse(`${reference} 0000000000`).toUTM()]
      : [];
  });

  return targets.map(([column, row]) =>
    Math.min(
      ...sources.map((source) =>
        Math.max(
          Math.abs(column - Math.floor(source.getEasting() / 100_000)),
          Math.abs(row - Math.floor(source.getNorthing() / 100_000)),
        ),
      ),
    ),
  );
}

it("keeps geometrically reachable seam squares within three counting steps", () => {
  for (const [longitude, latitude, region, targets] of [
    [
      8,
      51.5,
      "34U",
      [
        [3, 62],
        [4, 62],
      ],
    ],

    [
      8,
      51.5,
      "34V",
      [
        [3, 62],
        [4, 63],
      ],
    ],
    [-113, 26, "14R", [[3, 35]]],

    [
      6,
      24,
      "30P",
      [
        [1, 15],
        [1, 16],
        [1, 17],
      ],
    ],
  ] as const) {
    const viewport = new WebMercatorViewport({
      longitude,
      latitude,
      zoom: 5,
      width: 1112,
      height: 934,
    });

    const { labels } = render(viewport);
    const distances = countingDistances(labels, region, targets);

    expect(Math.max(...distances), region).toBeLessThanOrEqual(3);
  }
});

it("names every 100 km square at the next zoom level", () => {
  const viewport = new WebMercatorViewport({
    longitude: 8.5,
    latitude: 20.5,
    zoom: 6,
    width: 317,
    height: 463,
  });

  const named = drawnReferences(render(viewport).labels);

  expect(named).toEqual(expect.arrayContaining(["32Q LG", "32Q MG", "32Q NG", "32Q MH", "32Q MJ"]));
});

it.each([
  [6, 24, 1112, 934, "31S"],
  [7.5, 19.75, 339, 463, "32R"],
] as const)(
  "keeps sampled squares within two counting steps at %s, %s in a %s by %s pane (%s)",
  (longitude, latitude, width, height, region) => {
    const viewport = new WebMercatorViewport({ longitude, latitude, width, height, zoom: 5 });
    const { labels } = render(viewport);

    const sources = labels.flatMap((label) => {
      const text = label.drawnText.replace("\n", " ");
      const reference = text.match(/\b\d{1,2}[C-HJ-NP-X] [A-HJ-NP-Z]{2}\b/)?.[0];

      return label.zone === region && reference ? [MGRS.parse(reference).toUTM()] : [];
    });

    let checked = 0;
    let worst = 0;

    for (let x = 4; x < width; x += 6) {
      for (let y = 4; y < height; y += 6) {
        const [lng, lat] = viewport.unproject([x, y]);
        const square = MGRS.from(Point.degrees(lng!, lat!));

        if (`${square.getZone()}${square.getBand()}` !== region) continue;
        const target = square.toUTM();

        const distance = Math.min(
          ...sources.map((source) =>
            Math.max(
              Math.abs(
                Math.floor(target.getEasting() / 100_000) -
                  Math.floor(source.getEasting() / 100_000),
              ),
              Math.abs(
                Math.floor(target.getNorthing() / 100_000) -
                  Math.floor(source.getNorthing() / 100_000),
              ),
            ),
          ),
        );

        worst = Math.max(worst, distance);
        checked++;
      }
    }

    expect(checked).toBeGreaterThan(0);
    expect(worst).toBeLessThanOrEqual(2);
  },
);

it("keeps the lower boundary squares within three counting steps above the zoom controls", () => {
  const viewport = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 21,
    width: 1112,
    height: 934,
    zoom: 5,
  });

  const { labels } = render(viewport, undefined, 0, "satellite", [
    { x: 12, y: 834, width: 40, height: 88 },
  ]);

  const distances = countingDistances(labels, "30P", [
    [6, 12],
    [7, 12],
    [8, 12],
  ]);

  expect(Math.max(...distances)).toBeLessThanOrEqual(3);
});

it.each([
  [10.7, 21, 30, 19.3296],
  [9.330322265625, 19.8, 29, 19.971],
] as const)(
  "keeps narrow overview plates below the measured baseline at %s, %s",
  (longitude, latitude, count, coverage) => {
    const viewport = new WebMercatorViewport({
      longitude,
      latitude,
      width: 339,
      height: 463,
      zoom: 5,
    });

    const { labels } = render(viewport, undefined, 0, "satellite", [
      { x: 286.65625, y: 12, width: 40, height: 232 },
      { x: 12, y: 363, width: 40, height: 88 },
      { x: 60, y: 434, width: 65.75, height: 15 },
    ]);

    const plateArea = labels.reduce((area, label) => {
      const { halfWidth, halfHeight } = renderedLabelBox(label, viewport);

      return area + 4 * halfWidth * halfHeight;
    }, 0);

    expect(labels.length).toBeGreaterThan(0);
    expect(labels.length).toBeLessThanOrEqual(count);
    expect((100 * plateArea) / (viewport.width * viewport.height)).toBeLessThan(coverage);
  },
);

it("reserves boundary identifiers for regions without an interior name", () => {
  const viewport = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 21,
    width: 1112,
    height: 934,
    zoom: 5,
  });

  const { labels } = render(viewport);

  const named = new Set(
    labels.flatMap((label) => (label.placement === "square" ? [label.zone] : [])),
  );

  expect(named.has("32Q")).toBe(true);

  for (const label of labels) {
    if (label.placement === "boundary") expect(named.has(label.zone), label.text).toBe(false);
  }
});

it("names an unnamed zone just inside its west or east edge", () => {
  const viewport = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 83,
    width: 1117,
    height: 811,
    zoom: 5.5,
  });

  const { labels, geometry } = render(viewport);
  const edges = new Set<string>();

  for (const label of labels) {
    if (label.placement !== "boundary") continue;
    const { zone } = geometry.cells.find((cell) => cell.zone.name === label.zone)!;
    const plate = renderedLabelBox(label, viewport);
    const [west] = viewport.project([zone.bounds[0], zone.bounds[1]]);
    const [east] = viewport.project([zone.bounds[2], zone.bounds[1]]);
    const fromWest = plate.x - plate.halfWidth - west!;
    const fromEast = east! - plate.x - plate.halfWidth;

    expect(Math.min(fromWest, fromEast), label.text).toBeGreaterThanOrEqual(0);

    if (fromWest < plate.halfWidth) edges.add(`${label.zone} west`);

    if (fromEast < plate.halfWidth) edges.add(`${label.zone} east`);
  }

  expect(edges).toEqual(new Set(["31X east", "33X west"]));
});

it.each(["camera", "pane"])(
  "keeps interior square membership through substantial %s changes",
  (motion) => {
    const seen = new Map<string, number[]>();
    let compared = 0;

    for (const frame of [0, 1, 2, 1, 0]) {
      const viewport = new WebMercatorViewport({
        longitude: 6 + (motion === "camera" ? frame * 0.37 : 0),
        latitude: 24 + (motion === "camera" ? frame * 0.21 : 0),
        width: 1112 - (motion === "pane" ? frame * 153 : 0),
        height: 934 - (motion === "pane" ? frame * 117 : 0),
        zoom: 5,
      });

      const { labels } = render(viewport);

      const coordinates = namedSquares(labels)
        .filter((text) => text.startsWith("32Q "))
        .map((text) => MGRS.parse(text).toUTM())
        .filter((point) => point.getNorthing() >= 2_200_000 && point.getNorthing() < 2_500_000);

      const previous = seen.get("32Q");

      const indices = coordinates
        .map((point) => point.getEasting() + point.getNorthing() * 10)
        .sort((a, b) => a - b);

      expect(indices.length).toBeGreaterThan(0);

      if (previous) {
        expect(indices).toEqual(previous);
        compared++;
      }

      seen.set("32Q", indices);
    }

    expect(compared).toBeGreaterThan(0);
  },
);

it("gives every visible zone its own name", () => {
  const original = buildMgrsGrid(WIDE, 7);
  expect(original.cells.find((cell) => cell.zone.name === "31V")!.lines).toHaveLength(90);
  const { labels } = render(viewportForBounds(WIDE, 7), WIDE);

  for (const zone of original.cells.map((cell) => cell.zone.name)) {
    expect(
      labels.some((label) => label.zone === zone && label.drawnText.startsWith(`${zone} `)),
      zone,
    ).toBe(true);
  }

  expect(labels.filter((label) => label.zone === "31V").length).toBeGreaterThan(1);
});

it.each(["camera", "pane", "camera-wide"])(
  "keeps metric references contained and repeatable through consecutive %s states",
  (motion) => {
    let checked = 0;

    for (const world of [0, 360]) {
      for (const [longitude, latitude] of [
        [10.7, 37],
        [10.7, 70.3],
        [10.7, 83],
        [12, 64],
      ]) {
        for (const zoom of [5, 6, 7, 8.01, 10.99, 11.01, 14.01]) {
          for (const [width, height] of [
            [1117, 811],
            [317, 463],
            [637, 327],
          ] as const) {
            const initial = new WebMercatorViewport({ longitude, latitude, zoom, width, height });
            let previous: Map<string, number[]> | undefined;
            const states = new Map<number, gridLabels.MgrsGridLabel[]>();
            const wide = motion.endsWith("-wide");
            const camera = motion.startsWith("camera");
            const frames = wide ? [0, 1, 2, 3, 2, 1, 0] : [0, 1, 2, 1, 0];
            const horizontalStep = wide ? 120 : 0.02;
            const verticalStep = wide ? 80 : 0.01;

            for (const frame of frames) {
              const [lng, lat] = initial.unproject([
                initial.width / 2 + (camera ? frame * horizontalStep : 0),
                initial.height / 2 + (camera ? frame * verticalStep : 0),
              ]);

              const viewport = new WebMercatorViewport({
                zoom: zoom + (wide ? frame * 0.25 : 0),
                longitude: lng,
                latitude: lat,
                width: width + (motion === "pane" ? frame * 0.02 : 0),
                height: height - (motion === "pane" ? frame * 0.02 : 0),
              });

              const insets =
                world === 360 && width === 317 && zoom === 6
                  ? [{ x: viewport.width - 51.765625, y: 12, width: 40, height: 232 }]
                  : [];

              const { labels, geometry, layers } = render(
                viewport,
                undefined,
                world,
                "satellite",
                insets,
              );

              const where = JSON.stringify({
                motion,
                frame,
                world,
                longitude: viewport.longitude,
                latitude: viewport.latitude,
                zoom: viewport.zoom,
                width: viewport.width,
                height: viewport.height,
              });

              const [west, south, east, north] = viewport.getBounds();

              const named = new Set(
                labels
                  .filter(
                    (label) =>
                      label.placement === "square" ||
                      label.placement === "boundary" ||
                      ("full" in label && label.full && label.prefix.startsWith(`${label.zone} `)),
                  )
                  .map((label) => label.zone),
              );

              for (const cell of geometry.cells) {
                const left = Math.max(west + world, cell.bounds[0]);
                const right = Math.min(east + world, cell.bounds[2]);
                const bottom = Math.max(south, cell.bounds[1]);
                const top = Math.min(north, cell.bounds[3]);

                if (left >= right || bottom >= top) continue;

                if (
                  !cell.lines.some(({ path: [a, b] }) => {
                    const clip = clipLabelSegment(a!, b!, {
                      left,
                      right,
                      top: bottom,
                      bottom: top,
                    });

                    return clip && clip[0] < clip[1];
                  })
                )
                  continue;

                const sw = viewport.project([left - world, bottom]);
                const ne = viewport.project([right - world, top]);

                const p = UTM.from(
                  Point.degrees((left + right) / 2 - world, (bottom + top) / 2),
                  cell.zone.number,
                  cell.zone.hemisphere,
                );

                const square = MGRS.getColumnRowId(
                  p.getEasting(),
                  p.getNorthing(),
                  cell.zone.number,
                );

                const reference = `${cell.zone.name}\n${square}`;

                const box = {
                  halfWidth: mgrsTextWidth(reference, 12) / 2 + 4,
                  halfHeight: 14,
                };

                if (
                  !wide &&
                  2 * box.halfWidth <= ne[0]! - sw[0]! &&
                  2 * box.halfHeight <= sw[1]! - ne[1]!
                )
                  expect(named.has(cell.zone.name), `${where}: ${cell.zone.name}`).toBe(true);
              }

              const boxes: LabelBox[] = [];
              const current = new Map<string, number[]>();

              for (const label of labels.filter(
                (label) => label.placement === "square" || label.placement === "boundary",
              )) {
                checked++;
                const labelWhere = `${where}: ${label.text}`;
                const zone = geometry.cells.find((cell) => cell.zone.name === label.zone)!.zone;

                const box = {
                  x: label.pixelOffset[0],
                  y: label.pixelOffset[1],
                  halfWidth: mgrsTextWidth(label.text, 12) / 2 + 4,
                  halfHeight: (12 * label.text.split("\n").length) / 2 + 2,
                };

                const p = viewport.project(label.position);
                const screen = { ...box, x: p[0]! + box.x, y: p[1]! + box.y };
                const sw = viewport.project([zone.bounds[0] - world, zone.bounds[1]]);
                const ne = viewport.project([zone.bounds[2] - world, zone.bounds[3]]);
                expect(screen.x - box.halfWidth, labelWhere).toBeGreaterThanOrEqual(
                  Math.max(0, sw[0]!) - 0.00001,
                );
                expect(screen.x + box.halfWidth, labelWhere).toBeLessThanOrEqual(
                  Math.min(viewport.width, ne[0]!) + 0.00001,
                );
                expect(screen.y - box.halfHeight, labelWhere).toBeGreaterThanOrEqual(
                  Math.max(0, ne[1]!) - 0.00001,
                );
                expect(screen.y + box.halfHeight, labelWhere).toBeLessThanOrEqual(
                  Math.min(viewport.height, sw[1]!) + 0.00001,
                );

                for (const other of boxes) {
                  expect(
                    screen.x + screen.halfWidth <= other.x - other.halfWidth ||
                      other.x + other.halfWidth <= screen.x - screen.halfWidth ||
                      screen.y + screen.halfHeight <= other.y - other.halfHeight ||
                      other.y + other.halfHeight <= screen.y - screen.halfHeight,
                    labelWhere,
                  ).toBe(true);
                }

                for (const inset of insets) {
                  expect(
                    screen.x + screen.halfWidth <= inset.x ||
                      inset.x + inset.width <= screen.x - screen.halfWidth ||
                      screen.y + screen.halfHeight <= inset.y ||
                      inset.y + inset.height <= screen.y - screen.halfHeight,
                    labelWhere,
                  ).toBe(true);
                }

                boxes.push(screen);

                if (!label.text.includes("\n")) continue;
                current.set(label.text, [screen.x, screen.y]);
                const before = previous?.get(label.text);

                if (!wide && before)
                  expect(
                    Math.hypot(screen.x - before[0]!, screen.y - before[1]!),
                    labelWhere,
                  ).toBeLessThan(1);
                const [lng, lat] = viewport.unproject([screen.x, screen.y]);
                const ground = UTM.from(Point.degrees(lng!, lat!), zone.number, zone.hemisphere);

                const square = MGRS.getColumnRowId(
                  ground.getEasting(),
                  ground.getNorthing(),
                  zone.number,
                );

                expect(label.text.replace("\n", " "), labelWhere).toBe(`${zone.name} ${square}`);
                const layer = layers.find((layer) => layer.id.endsWith(`:${label.placement}`))!;
                expect(layer.props.getSize, labelWhere).toBe(12);
                expect(layer.props.background, labelWhere).toBe(true);
                const rows = textRows(layer.props.data);
                expect(
                  rows.filter((row) => row.text === label.text),
                  labelWhere,
                ).toHaveLength(1);
              }

              if (!wide && previous)
                expect([...current.keys()], where).toEqual([...previous.keys()]);

              if (wide && states.has(frame)) expect(labels, where).toEqual(states.get(frame));

              states.set(frame, labels);
              previous = current;
            }
          }
        }
      }
    }

    expect(checked).toBeGreaterThan(0);
  },
  30_000,
);

it("names exactly the squares the view lies in", () => {
  const { labels, layers } = render(viewportForBounds(DETAIL, 15), DETAIL);
  const references = new Set(drawnReferences(labels));
  expect(references).toEqual(new Set(["31X EG", "31X FG"]));
  const identifiers = labels.filter((label) => label.placement === "square");
  expect(new Set(identifiers.map((label) => label.text)).size).toBe(identifiers.length);
  expect(identifiers.length).toBeLessThanOrEqual(references.size);

  const spelledByValues = new Set(
    labels.flatMap((label) =>
      "full" in label && label.full && label.drawnText.includes(label.reference)
        ? [label.reference]
        : [],
    ),
  );

  for (const label of identifiers)
    expect(spelledByValues.has(label.text.replace("\n", " ")), label.text).toBe(false);

  for (const layer of layers.filter((layer) => !layer.id.endsWith(":zone")))
    expect(layer.props.getSize).toBe(12);
  expect(labels.filter((label) => "full" in label && label.full).length).toBeLessThan(
    labels.length,
  );

  for (const label of labels) {
    if (!("full" in label) || !label.full) continue;
    const inSquare = String(label.value % 100_000).padStart(5, "0");

    expect(label.drawnText).toBe(`${label.reference} ${inSquare}`);
  }
});

it.each([
  { zoom: 6, precision: 100_000, kind: "identifier", expected: ["32U NC"] },
  {
    zoom: 6,
    precision: 100_000,
    kind: "full",
    expected: ["31U FA", "32U KA", "32U MV", "33U XQ"],
  },
  { zoom: 9.6, precision: 10_000, kind: "ordinary", expected: ["7", "8"] },
  { zoom: 9.6, precision: 10_000, kind: "rollover", expected: ["0", "1"] },
  { zoom: 9.6, precision: 10_000, kind: "full", expected: ["32U NC 90000", "32U NC 40000"] },
  { zoom: 13.4, precision: 1_000, kind: "ordinary", expected: ["16", "17"] },
  { zoom: 13.4, precision: 1_000, kind: "full", expected: ["32U PC 15000", "32U PC 61000"] },
  { zoom: 16.8, precision: 100, kind: "ordinary", expected: ["166", "167"] },
  { zoom: 16.8, precision: 100, kind: "full", expected: ["32U PC 16500", "32U PC 62300"] },
])("renders the $precision interval's $kind matrix cell", ({ zoom, precision, kind, expected }) => {
  const viewport = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 52,
    width: 1117,
    height: 811,
    zoom,
  });

  const [west, south, east, north] = viewport.getBounds();
  const bounds = { west, south, east, north };
  const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), zoom, bounds);

  const labels = gridLabelBuilder.buildMgrsGridLabels(geometry, bounds, {
    width: viewport.width,
    height: viewport.height,
    project: (position) => viewport.project(position),
    unproject: (position) => viewport.unproject(position),
    insets: [],
  });

  expect(new Set(geometry.cells.map((cell) => cell.precision))).toEqual(new Set([precision]));

  if (kind === "rollover") {
    const eastings = labels.flatMap((label) =>
      "axis" in label && label.axis === "easting" ? [label.value] : [],
    );

    expect(eastings).toEqual(expect.arrayContaining([590_000, 600_000, 610_000]));
  }

  const selected = labels.filter((label) => {
    if (!("full" in label)) return kind === "identifier";

    if (label.full) return kind === "full";

    return kind === "ordinary" || kind === "rollover";
  });

  const rendered = new Set<string>();

  for (const { props } of createMgrsGridLabelLayers({ data: selected })) {
    const rows = textRows(props.data);

    for (const [index, row] of rows.entries()) {
      const text = accessed(props.getText, row, { index, data: rows, target: [] });
      rendered.add(text);

      if (kind === "ordinary") {
        expect(text).toMatch(/^\d+$/);
        expect(text).toHaveLength(Math.log10(100_000 / precision));
      }

      if (kind === "rollover") expect(text).toMatch(/^\d+$/);

      if (kind === "identifier") expect(text).toMatch(/^\d+[A-Z][ \n][A-Z]{2}$/);
    }
  }

  if (kind === "full") {
    expect(rendered).toEqual(new Set(expected));
  } else {
    expect([...rendered]).toEqual(expect.arrayContaining(expected));
  }
});

it.each(["easting", "northing"])(
  "keeps ordinary %s labels short and full ones whole inside the square across a rollover",
  (axis) => {
    const center = UTM.point(32, Hemisphere.NORTH, 490_037, 260_073);

    const { layers } = render(
      new WebMercatorViewport({
        longitude: center.getLongitude(),
        latitude: center.getLatitude(),
        zoom: 17,
        width: 2000,
        height: 811,
      }),
    );

    const values = new Set<number>();
    let ordinary = 0;
    let full = 0;

    for (const layer of layers) {
      const { props } = layer;
      const rows = textRows(props.data);

      for (const [index, row] of rows.entries()) {
        if (!("axis" in row) || row.axis !== axis) continue;

        values.add(row.value);
        const text = accessed(props.getText, row, { index, data: rows, target: [] });

        if (row.full) {
          const inSquare = String(row.value % 100_000).padStart(5, "0");

          expect(text).toBe(`${row.reference} ${inSquare}`);
          full++;
          continue;
        }

        const hundreds = Math.floor((row.value % 100_000) / 100);

        expect(text).toBe(String(hundreds).padStart(3, "0"));
        ordinary++;
      }
    }

    const rollover = axis === "easting" ? 490_000 : 260_000;
    expect(values.has(rollover - 100)).toBe(true);
    expect(values.has(rollover)).toBe(true);
    expect(values.has(rollover + 100)).toBe(true);
    expect(ordinary).toBeGreaterThan(0);
    expect(full).toBeGreaterThan(0);
  },
);

it.each([360])(
  "keeps region names inside meridians and omits plates that cannot fit in world %s",
  (world) => {
    for (const longitude of [5.9, 6.1, 11.9, 12.1, 17.9, 23.9]) {
      for (const width of [637, 657]) {
        const viewport = new WebMercatorViewport({
          longitude,
          latitude: 47.3,
          zoom: 11,
          width,
          height: 327,
        });

        const { labels, geometry } = render(viewport, undefined, world);
        const sources = regionNameSources(viewport, geometry, labels);
        const where = `${longitude} E, ${width} px`;
        expect(sources.size, where).toBe(2);
        expect(
          labels.some((label) => "full" in label && label.full),
          where,
        ).toBe(true);

        for (const { zone } of geometry.cells) {
          const left = Math.max(0, viewport.project([zone.bounds[0] - world, 47.3])[0]!);
          const right = Math.min(width, viewport.project([zone.bounds[2] - world, 47.3])[0]!);
          const count = sources.get(`${zone.name}:${world}`)!;
          const fits = right - left >= mgrsTextWidth(zone.name, 12) + 8;

          if (fits) {
            expect(count, `${where} ${zone.name}`).toBeGreaterThan(0);
          } else {
            expect(count, `${where} ${zone.name}`).toBe(0);
          }
        }

        expect(Math.min(...sources.values()), where).toBe(width === 637 ? 0 : 1);
      }
    }
  },
);

it("selects readable corner values when the first boundary lines cannot fit full references", () => {
  const { labels } = render(
    new WebMercatorViewport({
      longitude: 10.1815,
      latitude: 36.8065,
      zoom: 14.01,
      width: 1117,
      height: 811,
    }),
  );

  for (const axis of ["easting", "northing"])
    expect(
      labels.filter(
        (label) =>
          "axis" in label &&
          label.axis === axis &&
          label.full &&
          label.prefix.startsWith("32S PF "),
      ).length,
      axis,
    ).toBeGreaterThan(0);
});

it("keeps a corner reference when only one line crosses a narrow non-intersection view", () => {
  const initial = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 70.3,
    zoom: 10.6,
    width: 317,
    height: 463,
  });

  for (const frame of [0, 1, 2, 1, 0]) {
    const viewport = new WebMercatorViewport({
      width: initial.width + frame,
      height: initial.height - frame,
      longitude: initial.longitude + frame * 0.00001,
      latitude: initial.latitude,
      zoom: initial.zoom,
    });

    const { labels } = render(viewport);
    const full = labels.filter((label) => "full" in label && label.full);
    expect(full.length).toBeGreaterThan(0);
    expect(
      full.some(
        (label) => label.prefix === "32W ND " && label.text === "0" && label.suffix === "0000",
      ),
    ).toBe(true);

    const spelledByValues = new Set(
      full.flatMap((label) =>
        "reference" in label && label.drawnText.includes(label.reference) ? [label.reference] : [],
      ),
    );

    for (const label of labels.filter((label) => label.placement === "square"))
      expect(spelledByValues.has(label.text.replace("\n", " ")), label.text).toBe(false);
  }
});

it.each([
  { zoom: 9.01, precision: 10_000, digits: 1 },
  { zoom: 12.21, precision: 1_000, digits: 2 },
  { zoom: 15.51, precision: 100, digits: 3 },
])(
  "keeps $digits principal digits on their own lines through consecutive frames at interval $precision",
  ({ zoom, precision, digits }) => {
    const initial = new WebMercatorViewport({
      longitude: 10.7,
      latitude: 70.3,
      zoom,
      width: 1117,
      height: 811,
    });

    let previous: Map<string, string> | undefined;

    for (const frame of [0, 1, 2, 1, 0]) {
      const [longitude, latitude] = initial.unproject([
        initial.width / 2 + frame * 0.02,
        initial.height / 2 + frame * 0.01,
      ]);

      const viewport = new WebMercatorViewport({
        longitude,
        latitude,
        width: initial.width + frame,
        height: initial.height - frame,
        zoom: zoom + frame * 0.00001,
      });

      const { labels, geometry } = render(viewport);
      const values = labels.filter((label) => "axis" in label);
      expect(values.length).toBeGreaterThan(0);
      const current = new Map<string, string>();

      for (const label of values) {
        expect(label.text).toHaveLength(digits);
        expect(Number(label.text) * precision).toBe(label.value % 100_000);
        const zone = geometry.cells.find((cell) => cell.zone.name === label.zone)!.zone;
        const p = UTM.from(Point.degrees(...label.position), zone.number, zone.hemisphere);
        const coordinate = label.axis === "easting" ? p.getEasting() : p.getNorthing();

        const own = UTM.point(
          zone.number,
          zone.hemisphere,
          label.axis === "easting" ? label.value : p.getEasting(),
          label.axis === "northing" ? label.value : p.getNorthing(),
        );

        const a = viewport.project(label.position);
        const b = viewport.project([own.getLongitude(), own.getLatitude()]);
        expect(Math.abs(coordinate - label.value)).toBeLessThan(precision / 2);
        expect(Math.hypot(a[0]! - b[0]!, a[1]! - b[1]!)).toBeLessThan(0.5);
        const key = [label.zone, label.axis, label.value, label.placement, label.full].join(":");
        current.set(key, label.text);

        if (previous?.has(key)) expect(label.text).toBe(previous.get(key));
      }

      if (previous)
        expect([...current.keys()].filter((key) => previous!.has(key)).length).toBeGreaterThan(0);
      previous = current;
    }
  },
);

it.each(["satellite", "street"] as const)(
  "renders every grid label on a plate with matching layout metrics over %s",
  (baseLayer) => {
    const point = UTM.point(31, Hemisphere.NORTH, 600_000, 8_600_000);
    const seen = new Set<string>();

    for (const viewport of [
      viewportForBounds(WIDE, 4),
      viewportForBounds(WIDE, 7),
      viewportForBounds(DETAIL, 15),
      new WebMercatorViewport({
        longitude: point.getLongitude(),
        latitude: point.getLatitude(),
        zoom: 11.01,
        width: 1117,
        height: 811,
      }),
      new WebMercatorViewport({ longitude: 12, latitude: 0, zoom: 8, width: 317, height: 463 }),
      new WebMercatorViewport({
        longitude: 7.5,
        latitude: 19.75,
        zoom: 5,
        width: 339,
        height: 463,
      }),
    ]) {
      const { labels, layers } = render(viewport, undefined, 0, baseLayer);

      for (const label of labels) {
        seen.add(label.placement);

        if ("full" in label && label.full) seen.add("full");
      }

      for (const layer of layers) {
        const { props } = layer;
        const rows = textRows(props.data);
        expect(props.pickable).toBe(false);

        const size = layer.id.endsWith(":zone") ? 18 : 12;
        expect(props.getSize).toBe(size);
        expect(rows).toHaveLength(
          labels.filter((label) => layer.id.endsWith(`:${label.placement}`)).length,
        );
        expect(props.background).toBe(true);
        expect(props.getColor).toEqual(THEMES[baseLayer].label);
        expect(props.getBackgroundColor).toEqual([
          ...THEMES[baseLayer].labelBackground.slice(0, 3),
          144,
        ]);
        expect(props.backgroundBorderRadius).toBe(4);
        expect(props.backgroundPadding).toEqual([4, 2]);
        expect(props.characterSet).toBe("0123456789ABCDEFGHJKLMNPQRSTUVWXYZ ");

        for (const [index, row] of rows.entries()) {
          const info = { index, data: rows, target: [] };
          const text = accessed(props.getText, row, info);
          expect(text).toBe(`${row.prefix}${row.text}${row.suffix}`);

          for (const glyph of text.replaceAll("\n", ""))
            expect(String(props.characterSet).includes(glyph), glyph).toBe(true);

          const offset = accessed(props.getPixelOffset, row, info);
          const width = mgrsTextWidth(text, size);
          const metrics = gridLabels.mgrsLabelMetrics(row);
          expect(metrics.halfWidth).toBe(width / 2 + 4);
          expect(metrics.halfHeight).toBe((size * text.split("\n").length) / 2 + 2);
          let anchorOffset = 0;
          let baselineOffset = 0;

          if (props.getTextAnchor === "start") {
            anchorOffset = width / 2;
          } else if (props.getTextAnchor === "end") {
            anchorOffset = -width / 2;
          }

          if (props.getAlignmentBaseline === "top") {
            baselineOffset = 6;
          } else if (props.getAlignmentBaseline === "bottom") {
            baselineOffset = -6;
          }

          expect(metrics.offsetX).toBeCloseTo(offset[0] + anchorOffset, 9);
          expect(metrics.offsetY).toBeCloseTo(offset[1] + baselineOffset, 9);

          if (["zone", "square", "boundary"].includes(row.placement)) {
            expect(props.getTextAnchor).toBe("middle");
            expect(props.getAlignmentBaseline).toBe("center");
            expect(offset).toEqual(row.pixelOffset);
          }

          if ("axis" in row) {
            expect(offset[0] + anchorOffset).toBeCloseTo(0, 9);
            expect(offset[1] + baselineOffset).toBeCloseTo(0, 9);
          }
        }
      }
    }

    for (const kind of ["zone", "square", "boundary", "full", "left", "bottom"])
      expect(seen.has(kind), kind).toBe(true);
  },
);

it.each([0, 360])(
  "selects one full value per axis from the first placeable southwest lines in world %s",
  (world) => {
    for (const [width, height, easting, northing] of [
      [1117, 811, 400_000, 3_900_000],
      [317, 463, 600_000, 4_100_000],
    ]) {
      const viewport = new WebMercatorViewport({
        longitude: 10.7,
        latitude: 37,
        zoom: 7,
        width,
        height,
      });

      const { labels } = render(viewport, undefined, world);
      expect(labels.filter((label) => label.placement === "square").length).toBeGreaterThan(0);
      const numeric = labels.filter((label) => "axis" in label);
      expect(numeric.length).toBeGreaterThan(0);
      expect(numeric.length).toBeLessThanOrEqual(4);

      for (const axis of ["easting", "northing"] as const) {
        const value = axis === "easting" ? easting : northing;
        expect(numeric).toContainEqual(
          expect.objectContaining({
            axis,
            precision: 100_000,
            value,
            suffix: "",
            placement: axis === "easting" ? "bottom" : "left",
            full: true,
          }),
        );
      }
    }
  },
);

it.each(["camera", "pane"])(
  "keeps the chosen coarse lines stable across consecutive %s states while placeability is unchanged",
  (motion) => {
    for (const world of [0, 360]) {
      for (const [width, height] of [
        [1117, 811],
        [317, 463],
      ]) {
        const initial = new WebMercatorViewport({
          longitude: 10.7,
          latitude: 37,
          zoom: 7,
          width,
          height,
        });

        const seen = new Map<number, string[]>();

        for (const frame of [0, 1, 2, 1, 0]) {
          const [longitude, latitude] = initial.unproject([
            initial.width / 2 + (motion === "camera" ? frame * 53 : 0),
            initial.height / 2 + (motion === "camera" ? frame * 37 : 0),
          ]);

          const viewport = new WebMercatorViewport({
            longitude,
            latitude,
            width: initial.width - (motion === "pane" ? frame * 53 : 0),
            height: initial.height - (motion === "pane" ? frame * 37 : 0),
            zoom: initial.zoom,
          });

          const { labels } = render(viewport, undefined, world);
          const numeric = labels.filter((label) => "axis" in label);
          const startingView = frame === 0;
          expect(numeric.length).toBeLessThanOrEqual(4);

          if (startingView) {
            expect(numeric.length).toBeGreaterThan(0);

            for (const axis of ["easting", "northing"])
              expect(numeric.filter((label) => label.axis === axis).length).toBeGreaterThan(0);
          }

          const keys = numeric.map((label) => `${label.zone}:${label.axis}:${label.value}`).sort();
          const earlier = seen.get(frame);

          if (earlier) expect(keys).toEqual(earlier);
          else seen.set(frame, keys);
        }
      }
    }
  },
);

it("falls through to the next northing when a control covers the southwest reference", () => {
  const viewport = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 37,
    zoom: 7,
    width: 1117,
    height: 811,
  });

  const fullNorthings = (labels: RenderedLabel[]) =>
    labels.flatMap((label) =>
      "axis" in label && label.axis === "northing" && label.full
        ? [{ label, plate: renderedLabelBox(label, viewport) }]
        : [],
    );

  const open = fullNorthings(render(viewport).labels);

  const { plate } = open.reduce((lowest, value) =>
    value.plate.y > lowest.plate.y ? value : lowest,
  );

  const control = {
    x: plate.x - plate.halfWidth,
    y: plate.y - plate.halfHeight,
    width: 2 * plate.halfWidth,
    height: 2 * plate.halfHeight,
  };

  const covered = fullNorthings(render(viewport, undefined, 0, "satellite", [control]).labels);

  const replacement = covered.find(
    ({ label }) =>
      !open.some(({ label: other }) => other.zone === label.zone && other.value === label.value),
  );

  expect(replacement).toBeDefined();
  expect(replacement!.plate.y).toBeLessThan(plate.y);
  expect(replacement!.label.drawnText).toMatch(/^\d{1,2}[C-HJ-NP-X] [A-HJ-NP-Z]{2}$/);
});

it("omits a coarse axis whose southwest candidates are all blocked without dropping the other axis", () => {
  const viewport = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 37,
    zoom: 7,
    width: 1117,
    height: 811,
  });

  const [west, south, east, north] = viewport.getBounds();
  const bounds = { west, south, east, north };
  const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), viewport.zoom, bounds);

  const labels = gridLabelBuilder.buildMgrsGridLabels(geometry, bounds, {
    width: viewport.width,
    height: viewport.height,
    project: (position) => viewport.project(position),
    unproject: (position) => viewport.unproject(position),
    insets: [{ x: 0, y: viewport.height / 2, width: viewport.width, height: viewport.height / 2 }],
  });

  expect(labels.filter((label) => label.placement === "square").length).toBeGreaterThan(0);
  expect(labels.filter((label) => label.placement === "bottom")).toHaveLength(0);
  expect(
    labels.filter(
      (label) => "axis" in label && label.axis === "northing" && label.placement === "left",
    ).length,
  ).toBeGreaterThan(0);
});

it.each([360])(
  "labels each visible square at most once through camera and pane changes in world %s",
  (world) => {
    for (const [width, height] of [
      [1117, 811],
      [317, 463],
    ]) {
      const initial = new WebMercatorViewport({
        longitude: 10.7,
        latitude: 37,
        zoom: 7,
        width,
        height,
      });

      for (const frame of [0, 1, 2, 1, 0]) {
        const [longitude, latitude] = initial.unproject([
          initial.width / 2 + frame * 0.02,
          initial.height / 2 + frame * 0.01,
        ]);

        const viewport = new WebMercatorViewport({
          longitude,
          latitude,
          width: initial.width + frame,
          height: initial.height - frame,
          zoom: initial.zoom,
        });

        const { labels, geometry } = render(viewport, undefined, world);
        const identifiers = labels.filter((label) => label.placement === "square");
        expect(identifiers.length).toBeGreaterThan(0);
        expect(identifiers.length).toBe(
          new Set(identifiers.map((label) => label.text.replace("\n", " "))).size,
        );

        for (const label of identifiers) {
          const zone = geometry.cells.find((cell) => cell.zone.name === label.zone)!.zone;
          const point = UTM.from(Point.degrees(...label.position), zone.number, zone.hemisphere);
          expect(label.text.replace("\n", " ")).toBe(
            `${zone.name} ${MGRS.getColumnRowId(point.getEasting(), point.getNorthing(), zone.number)}`,
          );
          expect(
            labels.some(
              (other) =>
                other.placement === "boundary" &&
                other.text.replace("\n", " ") === label.text.replace("\n", " "),
            ),
          ).toBe(false);
        }
      }
    }
  },
);

it.each([7, 11.01, 14.01])(
  "retains square references around a 100 km crossing with active zoom %s",
  (zoom) => {
    const point = UTM.point(31, Hemisphere.NORTH, 600_000, 8_600_000);

    const initial = new WebMercatorViewport({
      longitude: point.getLongitude(),
      latitude: point.getLatitude(),
      zoom,
      width: 1117,
      height: 811,
    });

    for (const frame of [0, 1, 0]) {
      const viewport = new WebMercatorViewport({
        longitude: initial.longitude,
        latitude: initial.latitude,
        zoom: initial.zoom,
        width: initial.width + frame,
        height: initial.height - frame,
      });

      const { labels } = render(viewport);

      const references = new Set(
        labels.flatMap((label) => {
          if (label.placement === "square" || label.placement === "boundary") {
            return [label.text];
          }

          const drawn = `${label.prefix}${label.text}${label.suffix}`;

          if (
            "axis" in label &&
            (drawn === label.reference || drawn.startsWith(`${label.reference} `))
          ) {
            return [label.reference];
          }

          return [];
        }),
      );

      for (const reference of ["31X EF", "31X EG", "31X FF", "31X FG"])
        expect(references.has(reference), reference).toBe(true);
    }
  },
);

it("keeps identifiers through a camera wrap across the date seam", () => {
  const bounds = { west: 178.3, east: 182.1, south: -18.7, north: -16.3 };
  const initial = viewportForBounds(bounds, 7);
  let previous: string[] | undefined;

  for (const longitude of [initial.longitude, initial.longitude - 360, initial.longitude]) {
    const { labels } = render(
      new WebMercatorViewport({
        longitude,
        latitude: initial.latitude,
        zoom: initial.zoom,
        width: initial.width,
        height: initial.height,
      }),
      bounds,
    );

    const references = labels
      .flatMap((label) => (label.placement === "square" ? [label.text] : []))
      .sort();

    expect(references.some((text) => text.startsWith("60K "))).toBe(true);
    expect(references.some((text) => text.startsWith("1K "))).toBe(true);

    if (previous) expect(references).toEqual(previous);
    previous = references;
  }
});

it("names the same squares across a pan as it would naming each frame from scratch", () => {
  const start = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 48.2,
    zoom: 5,
    width: 1117,
    height: 811,
  });

  const frames = [0, 1, 2, 3].map((step) => {
    const [longitude, latitude] = start.unproject([
      start.width / 2 + step * 137,
      start.height / 2 - step * 91,
    ]);

    return new WebMercatorViewport({ longitude, latitude, zoom: 5, width: 1117, height: 811 });
  });

  const drawn = (viewport: WebMercatorViewport) =>
    render(viewport)
      .labels.map(
        (label) =>
          `${label.placement}|${label.drawnText}|${label.position.join(",")}|` +
          label.drawn.pixelOffset.join(","),
      )
      .sort();

  const panned = frames.map(drawn);

  const fromScratch = frames.map((viewport) => {
    resetSquareDistributions();

    return drawn(viewport);
  });

  expect(panned.flat().filter((label) => label.startsWith("square|")).length).toBeGreaterThan(0);
  expect(panned).toEqual(fromScratch);
});

it("draws the same labels across a pan through one grid as a fresh grid draws per frame", () => {
  const start = new WebMercatorViewport({
    longitude: -22.9133,
    latitude: -69.4211,
    zoom: 5,
    width: 1117,
    height: 811,
  });

  const [west, south, east, north] = start.getBounds();
  const bounds = { west, south, east, north };
  const grid = () => buildMgrsGrid(updateMgrsGridBounds(bounds), 5, bounds);

  const frames = [0, 1, 2, 3].map((step) => {
    const [longitude, latitude] = start.unproject([
      start.width / 2 + step * 41,
      start.height / 2 + step * 29,
    ]);

    return new WebMercatorViewport({ longitude, latitude, zoom: 5, width: 1117, height: 811 });
  });

  const drawn = (viewport: WebMercatorViewport, geometry: ReturnType<typeof grid>) => {
    const layer = new MgrsGridLabelLayer({ id: "pan", geometry, bounds, mapInsets: [] });
    Object.defineProperty(layer, "context", { value: { viewport }, configurable: true });

    return layer
      .renderLayers()
      .flatMap(({ props }) => textRows(props.data))
      .map(
        (label) =>
          `${label.placement}|${gridLabels.mgrsLabelText(label)}|${label.position.join(",")}|` +
          label.pixelOffset.join(","),
      )
      .sort();
  };

  const shared = grid();
  const panned = frames.map((viewport) => drawn(viewport, shared));

  const fresh = frames.map((viewport) => {
    resetSquareDistributions();

    return drawn(viewport, grid());
  });

  expect(panned.flat().filter((label) => label.startsWith("boundary|")).length).toBeGreaterThan(0);
  expect(panned).toEqual(fresh);
});

it("names the same squares after a zoom change as a fresh start does", async () => {
  const layoutAt = (zoom: number) => {
    const viewport = new WebMercatorViewport({
      longitude: 10.7,
      latitude: 48.2,
      zoom,
      width: 1117,
      height: 811,
    });

    const [west, south, east, north] = viewport.getBounds();
    const bounds = { west, south, east, north };

    return [
      buildMgrsGrid(updateMgrsGridBounds(bounds), zoom, bounds),
      bounds,
      {
        width: viewport.width,
        height: viewport.height,
        project: (position: number[]) => viewport.project(position),
        unproject: (position: number[]) => viewport.unproject(position),
        insets: [],
      },
    ] as const;
  };

  const squares = (labels: gridLabels.MgrsGridLabel[]) =>
    labels.flatMap((label) => (label.placement === "square" ? [label.text] : []));

  gridLabelBuilder.buildMgrsGridLabels(...layoutAt(5));
  const afterZoom = squares(gridLabelBuilder.buildMgrsGridLabels(...layoutAt(5.5)));
  vi.resetModules();
  const fresh = await import("./mgrs-grid-labels");

  expect(afterZoom.length).toBeGreaterThan(0);
  expect(afterZoom).toEqual(squares(fresh.buildMgrsGridLabels(...layoutAt(5.5))));
});

it.each([
  [-12.2, -25.6],
  [6, -25.6],
])(
  "names a zone edge only where the plate sits on that square at %s, %s",
  (longitude, latitude) => {
    const viewport = new WebMercatorViewport({
      longitude,
      latitude,
      zoom: 8,
      width: 317,
      height: 463,
    });

    const { labels } = render(viewport);

    const identifiers = labels.filter(
      (label) => label.placement === "square" || label.placement === "boundary",
    );

    expect(identifiers.length).toBeGreaterThan(0);

    for (const label of identifiers) {
      const plate = renderedLabelBox(label, viewport);
      const [lng, lat] = viewport.unproject([plate.x, plate.y]);
      const ground = MGRS.from(Point.degrees(lng!, lat!));
      expect(label.drawnText.replace("\n", " ")).toBe(
        `${ground.getZone()}${ground.getBand()} ${ground.getColumnRowId()}`,
      );
    }
  },
);

it("labels one visible piece of a line the pane splits in two, never the gap between them", () => {
  const zoom = 8;
  const width = 3000;
  const height = 811;
  const northing = 8_770_000;
  const crest = UTM.point(33, Hemisphere.NORTH, 500_000, northing);

  const [, top] = new WebMercatorViewport({
    longitude: 15,
    latitude: crest.getLatitude(),
    zoom,
    width,
    height,
  }).unproject([width / 2, height / 2 + 8]);

  const [, latitude] = new WebMercatorViewport({
    longitude: 15,
    latitude: top!,
    zoom,
    width,
    height,
  }).unproject([width / 2, height]);

  const viewport = new WebMercatorViewport({ longitude: 15, latitude, zoom, width, height });

  const lineAt = (x: number) => {
    const [lng] = viewport.unproject([x, 0]);
    const easting = UTM.from(Point.degrees(lng!, 79), 33, Hemisphere.NORTH).getEasting();
    const point = UTM.point(33, Hemisphere.NORTH, easting, northing);

    return viewport.project([point.getLongitude(), point.getLatitude()])[1]!;
  };

  expect(lineAt(width / 2)).toBeLessThan(0);
  expect(lineAt(0)).toBeGreaterThan(20);
  expect(lineAt(width)).toBeGreaterThan(20);

  const value = render(viewport).labels.find(
    (label) => "axis" in label && label.zone === "33X" && label.value === northing,
  );

  expect(value).toBeDefined();
  const plate = renderedLabelBox(value!, viewport);
  expect(plate.y - plate.halfHeight).toBeGreaterThanOrEqual(0);
  expect(lineAt(plate.x)).toBeGreaterThan(0);
});

it.each([4, 10])(
  "keeps bottom values off the attribution bar when the grid ends %s px above the screen edge",
  (gap) => {
    const viewport = new WebMercatorViewport({
      longitude: 7.6,
      latitude: 47.8,
      zoom: 7.5,
      width: 777,
      height: 712,
    });

    const [west, , east, north] = viewport.getBounds();
    const [, south] = viewport.unproject([0, viewport.height - gap]);
    const bounds = { west, south: south!, east, north };
    const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), viewport.zoom, bounds);

    const labels = gridLabelBuilder.buildMgrsGridLabels(geometry, bounds, {
      width: viewport.width,
      height: viewport.height,
      project: (position) => viewport.project(position),
      unproject: (position) => viewport.unproject(position),
      insets: [],
    });

    const eastings = labels.filter((label) => "axis" in label && label.axis === "easting");

    expect(eastings.length).toBeGreaterThan(0);

    for (const label of eastings) {
      const metrics = gridLabels.mgrsLabelMetrics(label);
      const [, y] = viewport.project(label.position);

      expect(y! + metrics.offsetY + metrics.halfHeight, label.text).toBeLessThanOrEqual(
        viewport.height - 16,
      );
    }
  },
);

it("reads eastings along the bottom edge above the attribution and northings along the left edge", () => {
  const viewport = new WebMercatorViewport({
    longitude: 10.7,
    latitude: 21,
    zoom: 16.8,
    width: 1117,
    height: 811,
  });

  const { labels, geometry } = render(viewport);
  const values = labels.filter((label) => "axis" in label);

  expect(new Set(geometry.cells.map((cell) => cell.zone.name))).toEqual(new Set(["32Q"]));
  expect(
    values.filter((label) => "axis" in label && label.axis === "easting").length,
  ).toBeGreaterThan(3);
  expect(
    values.filter((label) => "axis" in label && label.axis === "northing").length,
  ).toBeGreaterThan(3);

  for (const label of values) {
    if (!("axis" in label)) continue;

    const plate = renderedLabelBox(label, viewport);
    const name = `${label.axis} ${label.value}`;

    if (label.axis === "easting") {
      const bottom = plate.y + plate.halfHeight;

      expect(bottom, name).toBeLessThanOrEqual(viewport.height - 16);
      expect(bottom, name).toBeGreaterThan(viewport.height - 24);
    } else {
      const left = plate.x - plate.halfWidth;

      expect(left, name).toBeGreaterThanOrEqual(0);
      expect(left, name).toBeLessThan(8);
    }
  }
});

it.each([
  { zoom: 2, named: false },
  { zoom: 3.5, named: false },
  { zoom: 4, named: true },
])("names a cage cell at zoom $zoom only once a reference is composable", ({ zoom, named }) => {
  const viewport = new WebMercatorViewport({
    longitude: 10,
    latitude: 48.5,
    width: 1392,
    height: 1034,
    zoom,
  });

  const [west, south, east, north] = viewport.getBounds();
  const bounds = { west, south, east, north };
  const { labels, geometry } = render(viewport);
  const names = labels.filter((label) => label.placement === "zone");

  expect(geometry.cells).toHaveLength(0);
  expect(names.length > 0, `zoom ${zoom}`).toBe(named);

  if (!named) return;

  expect(geometry.zones.length).toBeGreaterThan(0);

  for (const label of names) {
    const zone = geometry.zones.find((candidate) => candidate.name === label.zone)!;
    const west = viewport.project([zone.bounds[0], zone.bounds[1]]);
    const east = viewport.project([zone.bounds[2], zone.bounds[3]]);
    const plate = renderedLabelBox(label, viewport);

    expect(plate.x - plate.halfWidth, label.text).toBeGreaterThanOrEqual(west[0]!);
    expect(plate.x + plate.halfWidth, label.text).toBeLessThanOrEqual(east[0]!);
    expect(plate.y - plate.halfHeight, label.text).toBeGreaterThanOrEqual(east[1]!);
    expect(plate.y + plate.halfHeight, label.text).toBeLessThanOrEqual(west[1]!);
  }

  const drawn = new Set(names.map((label) => label.zone));

  const whole = geometry.zones.filter(
    (zone) =>
      zone.bounds[0] > bounds.west &&
      zone.bounds[2] < bounds.east &&
      zone.bounds[1] > bounds.south &&
      zone.bounds[3] < bounds.north,
  );

  expect(whole.length).toBeGreaterThan(0);

  for (const zone of whole) {
    const width =
      viewport.project([zone.bounds[2], zone.bounds[1]])[0]! -
      viewport.project([zone.bounds[0], zone.bounds[1]])[0]!;

    const metrics = gridLabels.mgrsLabelMetrics({
      zone: zone.name,
      position: [0, 0],
      text: zone.name,
      prefix: "",
      suffix: "",
      pixelOffset: [0, 0],
      placement: "zone",
    });

    if (2 * metrics.halfWidth <= width)
      expect(drawn.has(zone.name), `${zone.name} fits in ${width.toFixed(1)} px`).toBe(true);
  }
});
