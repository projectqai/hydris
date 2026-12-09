import { WebMercatorViewport } from "@deck.gl/core";
import { Hemisphere, Point } from "@ngageoint/grid-js";
import { UTM } from "@ngageoint/mgrs-js";
import { expect, it } from "vitest";

import { buildMgrsGrid, updateMgrsGridBounds } from "./mgrs-grid";
import { buildMgrsGridLabels } from "./mgrs-grid-labels";

function distanceToPath(point: number[], path: number[][]): number {
  return Math.min(
    ...path.slice(1).map((b, i) => {
      const a = path[i]!;
      const dx = b[0]! - a[0]!;
      const dy = b[1]! - a[1]!;
      const lengthSquared = dx * dx + dy * dy;

      const t =
        lengthSquared === 0
          ? 0
          : Math.max(
              0,
              Math.min(1, ((point[0]! - a[0]!) * dx + (point[1]! - a[1]!) * dy) / lengthSquared),
            );

      return Math.hypot(point[0]! - a[0]! - t * dx, point[1]! - a[1]! - t * dy);
    }),
  );
}

it.each([5.99, 14.99])(
  "keeps rendered segments on metric grid lines across camera and pane changes at zoom %s",
  (zoom) => {
    const center = UTM.point(33, Hemisphere.NORTH, 470_000, 9_300_000);

    const initial = new WebMercatorViewport({
      width: 1297,
      height: zoom <= 5.99 ? 2800 : 647,
      longitude: zoom <= 5.99 ? 15 : center.getLongitude(),
      latitude: zoom <= 5.99 ? 80 : center.getLatitude(),
      zoom,
    });

    let maximum = 0;
    let count = 0;
    let worst;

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

      const [west, south, east, north] = viewport.getBounds();
      const bounds = { west, south, east, north };
      const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), viewport.zoom, bounds);

      for (const cell of geometry.cells) {
        const { zone, precision } = cell;

        for (const { path } of cell.lines) {
          const [a, b] = path.map((point) => viewport.project(point));

          for (let i = 0; i <= 256; i++) {
            const t = i / 256;
            const screen = [a![0]! + t * (b![0]! - a![0]!), a![1]! + t * (b![1]! - a![1]!)];
            const [lng, lat] = viewport.unproject(screen);

            if (
              lng! < Math.max(west, cell.bounds[0]) ||
              lng! > Math.min(east, cell.bounds[2]) ||
              lat! < Math.max(south, cell.bounds[1]) ||
              lat! > Math.min(north, cell.bounds[3])
            )
              continue;

            const utm = UTM.from(
              Point.degrees(lng! - zone.longitudeOffset, lat!),
              zone.number,
              zone.hemisphere,
            );

            const easting = utm.getEasting();
            const northing = utm.getNorthing();

            const error = Math.min(
              ...[
                [Math.round(easting / precision) * precision, northing],
                [easting, Math.round(northing / precision) * precision],
              ].map(([e, n]) => {
                const point = UTM.point(zone.number, zone.hemisphere, e!, n!);

                const projected = viewport.project([
                  point.getLongitude() + zone.longitudeOffset,
                  point.getLatitude(),
                ]);

                return Math.hypot(projected[0]! - screen[0]!, projected[1]! - screen[1]!);
              }),
            );

            count++;

            if (error > maximum) worst = { frame, zone: zone.name, lng, lat, easting, northing };
            maximum = Math.max(maximum, error);
          }
        }
      }
    }

    expect(count).toBeGreaterThan(0);
    expect(maximum, JSON.stringify(worst)).toBeLessThan(0.5);
  },
);

it("keeps line labels on their projected strokes while panning", () => {
  const initial = new WebMercatorViewport({
    width: 913,
    height: 647,
    longitude: 7.3,
    latitude: 82.3,
    zoom: 5.99,
  });

  const [west, south, east, north] = initial.getBounds();

  const geometry = buildMgrsGrid(updateMgrsGridBounds({ west, south, east, north }), 5, {
    west,
    south,
    east,
    north,
  });

  let maximum = 0;
  let count = 0;

  for (let step = 0; step <= 12; step++) {
    const viewport = new WebMercatorViewport({
      width: initial.width,
      height: initial.height,
      zoom: initial.zoom,
      longitude: 7.3 + step * 0.13,
      latitude: 82.3 - step * 0.013,
    });

    const [west, south, east, north] = viewport.getBounds();

    const labels = buildMgrsGridLabels(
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

    for (const label of labels) {
      if (!("axis" in label)) continue;

      const paths = geometry.cells
        .filter((cell) => cell.zone.name === label.zone)
        .flatMap((cell) => cell.lines);

      const error = Math.min(
        ...paths.map(({ path }) =>
          distanceToPath(
            viewport.project(label.position),
            path.map((p) => viewport.project(p)),
          ),
        ),
      );

      maximum = Math.max(maximum, error);
      count++;
    }
  }

  expect(count).toBeGreaterThan(0);
  expect(maximum).toBeLessThan(0.5);
});
