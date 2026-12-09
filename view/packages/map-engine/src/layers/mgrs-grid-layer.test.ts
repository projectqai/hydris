import { WebMercatorViewport } from "@deck.gl/core";
import { ClipExtension } from "@deck.gl/extensions";
import { Point } from "@ngageoint/grid-js";
import { UTM } from "@ngageoint/mgrs-js";
import { describe, expect, it } from "vitest";

import { buildMgrsGrid, updateMgrsGridBounds } from "../utils/mgrs-grid";
import { MgrsGridLayer } from "./mgrs-grid-layer";

it("ramps zone strokes from a third of full width at zoom 2 to full width at zoom 3", () => {
  const initial = new WebMercatorViewport({
    width: 1000,
    height: 834,
    longitude: 8.7,
    latitude: 47.3,
    zoom: 1,
  });

  const [west, south, east, north] = initial.getBounds();
  const bounds = { west, south, east, north };
  const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), 1, bounds);
  const layer = new MgrsGridLayer({ id: "grid", geometry, bounds, baseLayer: "satellite" });
  expect(geometry.zoneLines.length).toBeGreaterThan(0);

  for (const [zoom, lineWidth, casingWidth] of [
    [-0.0028, 0.5, 4 / 3],
    [0, 0.5, 4 / 3],
    [1, 0.5, 4 / 3],
    [2, 0.5, 4 / 3],
    [2.25, 0.75, 2],
    [2.5, 1, 8 / 3],
    [2.75, 1.25, 10 / 3],
    [3, 1.5, 4],
    [5, 1.5, 4],
    [13, 1.5, 4],
    [19, 1.5, 4],
    [2, 0.5, 4 / 3],
  ] as const) {
    const viewport = new WebMercatorViewport({
      longitude: initial.longitude,
      latitude: initial.latitude,
      width: initial.width,
      height: initial.height,
      zoom,
    });

    Object.defineProperty(layer, "context", { value: { viewport }, configurable: true });
    const strokes = layer.renderLayers();
    expect(strokes).toHaveLength(2);

    for (const stroke of strokes) {
      const casing = stroke.id.endsWith(":casing");
      expect(stroke.props.data).toBe(geometry.zoneLines);
      expect(stroke.props.getWidth).toBeCloseTo(casing ? casingWidth : lineWidth, 10);
      expect(stroke.props.widthMinPixels).toBeCloseTo(casing ? casingWidth : lineWidth, 10);
      expect(stroke.props.getColor).toEqual(casing ? [16, 16, 16, 160] : [255, 255, 255, 160]);
    }

    expect(layer.props.geometry).toBe(geometry);
  }
});

describe.each([
  { latitude: 10, zooms: [8, 14] },
  { latitude: 37, zooms: [8] },
  { latitude: 47.3, zooms: [11] },
])("grid stroke density at latitude $latitude", ({ latitude, zooms }) => {
  it.each(zooms)(
    "thins cell lines spaced under a centimetre in proportion through camera and pane changes at zoom %s",
    (zoom) => {
      const view = {
        width: 1000,
        height: 834,
        longitude: 8.7,
        latitude,
        bearing: 37,
        zoom: zoom + 0.01,
      };

      const initial = new WebMercatorViewport(view);
      const [west, south, east, north] = initial.getBounds();
      const bounds = { west, south, east, north };
      const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), zoom, bounds);
      const layer = new MgrsGridLayer({ id: "grid", geometry, bounds, baseLayer: "satellite" });
      expect(geometry.cells.length).toBeGreaterThan(0);
      const origin = UTM.from(Point.degrees(8.7, latitude));
      const referenceSpacing = 96 / 2.54;

      for (const dz of [0.01, 0.02, 0.3, 0.53, 0.545, 0.6, 0.9, 1.01, 0.545, 0.01]) {
        for (const dw of [0, 6, 0]) {
          const viewport = new WebMercatorViewport({
            ...view,
            width: initial.width + dw,
            height: initial.height - dw,
            zoom: zoom + dz,
          });

          Object.defineProperty(layer, "context", { value: { viewport }, configurable: true });
          const strokes = layer.renderLayers();
          expect(strokes).toHaveLength(2 + geometry.cells.length * 2);
          const start = viewport.project([8.7, latitude]);

          for (const cell of geometry.cells) {
            const neighbour = UTM.point(
              origin.getZone(),
              origin.getHemisphere(),
              origin.getEasting() + cell.precision,
              origin.getNorthing(),
            );

            const end = viewport.project([neighbour.getLongitude(), neighbour.getLatitude()]);
            const spacing = Math.hypot(end[0]! - start[0]!, end[1]! - start[1]!);

            for (const stroke of strokes.filter((stroke) => stroke.props.data === cell.lines)) {
              const fullWidth = stroke.id.endsWith(":casing") ? 4 : 1.5;
              const width = stroke.props.widthMinPixels;

              if (spacing >= referenceSpacing) {
                expect(width).toBeCloseTo(fullWidth, 10);
              } else {
                // Ground scale assumes a sphere and this test's UTM projection uses an ellipsoid,
                // so the ratios agree to three decimals only.
                expect(width / spacing).toBeCloseTo(fullWidth / referenceSpacing, 3);
              }

              expect(stroke.props.getWidth).toBe(width);
            }
          }

          for (const stroke of strokes.filter(
            (stroke) => stroke.props.data === geometry.zoneLines,
          )) {
            expect(stroke.props.widthMinPixels).toBe(stroke.id.endsWith(":casing") ? 4 : 1.5);
          }
        }
      }
    },
  );
});

describe.each([180, -180])("grid cached at longitude %s", (longitude) => {
  it.each([17, 17.9, 18, 18.1, 18.6, 19.6])(
    "preserves easting stroke widths and zone clipping across camera wraps at zoom %s",
    (zoom) => {
      const initial = new WebMercatorViewport({
        width: 1000,
        height: 834,
        longitude,
        latitude: 10,
        zoom,
      });

      const [west, south, east, north] = initial.getBounds();
      const bounds = { west, south, east, north };
      const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), zoom, bounds);
      const layer = new MgrsGridLayer({ id: "grid", geometry, bounds, baseLayer: "satellite" });
      let rendered: ReturnType<typeof layer.renderLayers> = [];

      expect(geometry.cells).toHaveLength(2);

      for (const cameraLongitude of [179.99997, -180, -179.99996, 179.99998]) {
        const viewport = new WebMercatorViewport({
          longitude: cameraLongitude,
          latitude: initial.latitude,
          width: initial.width,
          height: initial.height,
          zoom: initial.zoom,
        });

        Object.defineProperty(layer, "context", { value: { viewport }, configurable: true });

        if (
          layer.shouldUpdateState({
            props: layer.props,
            oldProps: layer.props,
            context: layer.context,
            changeFlags: {
              dataChanged: false,
              propsChanged: false,
              updateTriggersChanged: false,
              extensionsChanged: false,
              viewportChanged: true,
              stateChanged: false,
              propsOrDataChanged: rendered.length === 0,
              somethingChanged: true,
            },
          })
        )
          rendered = layer.renderLayers();

        expect(rendered).toHaveLength(6);
        expect(new Set(rendered.map((stroke) => stroke.id)).size).toBe(rendered.length);

        for (const cell of geometry.cells) {
          const stroke = rendered.find(
            (candidate) => candidate.props.data === cell.lines && candidate.id.endsWith(":line"),
          )!;

          Object.defineProperty(stroke, "context", { value: { viewport }, configurable: true });
          Object.defineProperty(stroke, "internalState", { value: {}, configurable: true });

          expect(stroke.props.extensions[0]).toBeInstanceOf(ClipExtension);
          expect(stroke.props).toMatchObject({ clipBounds: cell.bounds, clipByInstance: false });

          const eastingPaths = cell.lines.filter(
            ({ path: [a, b] }) => Math.abs(b![1] - a![1]) > Math.abs(b![0] - a![0]),
          );

          expect(eastingPaths.length).toBeGreaterThan(0);

          for (const { path } of eastingPaths) {
            for (const point of path) {
              const [x] = stroke.projectPosition(point);
              const halfWidth = stroke.props.widthMinPixels / (2 * viewport.scale);
              const commonX = Math.fround(x);

              const renderedWidth =
                (Math.fround(commonX + halfWidth) - Math.fround(commonX - halfWidth)) *
                viewport.scale;

              expect(renderedWidth, `${cell.id}, camera ${cameraLongitude}`).toBeCloseTo(
                stroke.props.widthMinPixels,
                1,
              );
            }
          }

          const seam = cameraLongitude < 0 ? -180 : 180;

          const expectedX =
            viewport.projectPosition([seam, 10])[0] -
            viewport.projectPosition([Math.fround(cameraLongitude), 10])[0];

          const clipEdge = cell.zone.number === 60 ? cell.bounds[2] : cell.bounds[0];
          expect(stroke.projectPosition([clipEdge, 10])[0]).toBeCloseTo(expectedX, 10);
        }

        expect(layer.props.geometry).toBe(geometry);
      }
    },
  );
});
