import { WebMercatorViewport } from "@deck.gl/core";
import { expect, it } from "vitest";

import { MGRS_LABEL_ANCHORS } from "../layers/mgrs-grid-label-layer";
import type { MapInset } from "../types";
import { drawnLabelBox } from "./drawn-label-box.test-support";
import { boxesOverlap, type LabelBox } from "./label-box";
import { buildMgrsGrid, updateMgrsGridBounds } from "./mgrs-grid";
import { MGRS_EDGE_LABEL_STYLE, type MgrsGridLabel, mgrsLabelText } from "./mgrs-grid-label-style";
import { buildMgrsGridLabels } from "./mgrs-grid-labels";

function drawnBox(label: MgrsGridLabel, viewport: WebMercatorViewport): LabelBox {
  const anchor = MGRS_LABEL_ANCHORS[label.placement];
  const screen = viewport.project(label.position);

  return drawnLabelBox(
    mgrsLabelText(label),
    {
      ...anchor,
      padding: MGRS_EDGE_LABEL_STYLE.backgroundPadding,
      pixelOffset: [
        label.pixelOffset[0] + anchor.pixelOffset[0],
        label.pixelOffset[1] + anchor.pixelOffset[1],
      ],
    },
    [screen[0]!, screen[1]!],
  );
}

function layoutFor(viewport: WebMercatorViewport, insets: MapInset[] = []) {
  return {
    width: viewport.width,
    height: viewport.height,
    project: (p: [number, number]) => viewport.project(p),
    unproject: (p: [number, number]) => viewport.unproject(p),
    insets,
  };
}

it("draws no labels when a control covers the entire view", () => {
  const viewport = new WebMercatorViewport({
    width: 317,
    height: 463,
    longitude: 10.7,
    latitude: 70.3,
    zoom: 10.99,
  });

  const [west, south, east, north] = viewport.getBounds();
  const bounds = { west, south, east, north };
  const geometry = buildMgrsGrid(bounds, viewport.zoom);
  const layout = layoutFor(viewport);
  expect(buildMgrsGridLabels(geometry, bounds, layout).length).toBeGreaterThan(0);
  expect(
    buildMgrsGridLabels(geometry, bounds, {
      ...layout,
      insets: [{ x: 0, y: 0, width: viewport.width, height: viewport.height }],
    }),
  ).toHaveLength(0);
});

it("keeps every plate clear of the map controls", () => {
  let displaced = 0;
  let checked = 0;

  for (const state of [5, 8.01, 11.01, 14.01].flatMap((zoom) =>
    [21, 70.3].map((latitude) => ({ longitude: 10.7, latitude, zoom, width: 1112, height: 934 })),
  )) {
    const viewport = new WebMercatorViewport(state);
    const [west, south, east, north] = viewport.getBounds();
    const bounds = { west, south, east, north };
    const geometry = buildMgrsGrid(updateMgrsGridBounds(bounds), viewport.zoom, bounds);

    const insets = [
      { x: viewport.width / 2 - 20, y: 12, width: 40, height: viewport.height - 24 },
      { x: 12, y: viewport.height / 2 - 44, width: viewport.width - 24, height: 88 },
    ];

    const open = buildMgrsGridLabels(geometry, bounds, layoutFor(viewport));
    const labels = buildMgrsGridLabels(geometry, bounds, layoutFor(viewport, insets));

    if (labels.length !== open.length) displaced++;

    for (const label of labels) {
      const box = drawnBox(label, viewport);

      for (const inset of insets) {
        const control = {
          x: inset.x + inset.width / 2,
          y: inset.y + inset.height / 2,
          halfWidth: inset.width / 2,
          halfHeight: inset.height / 2,
        };

        expect(boxesOverlap(box, control), `${JSON.stringify(state)}: ${label.text}`).toBe(false);
      }

      checked++;
    }
  }

  expect(displaced).toBeGreaterThan(0);
  expect(checked).toBeGreaterThan(0);
});

it.each([false, true])(
  "restores identical labels when a view returns through camera and pane changes with rebuild=%s",
  (rebuild) => {
    let compared = 0;

    for (const { latitude, zoom } of [37, 70.3].flatMap((latitude) =>
      [7, 8.01, 11.01, 14.01].map((zoom) => ({ latitude, zoom })),
    )) {
      const initial = new WebMercatorViewport({
        width: 1117,
        height: 811,
        longitude: 10.7,
        latitude,
        zoom,
      });

      const sizes = [
        [1117, 811],
        [900, 700],
        [637, 327],
        [317, 463],
      ] as const;

      const [west, south, east, north] = initial.getBounds();

      const cached = buildMgrsGrid(
        updateMgrsGridBounds({ west, south, east, north }),
        initial.zoom,
        { west, south, east, north },
      );

      for (const motion of ["camera", "pane", "combined"]) {
        const states = new Map<number, ReturnType<typeof buildMgrsGridLabels>>();

        for (const frame of [0, 1, 2, 3, 2, 1, 0]) {
          const pan = motion === "pane" ? 0 : frame;

          const [longitude, latitude] = initial.unproject([
            initial.width / 2 + pan * 120,
            initial.height / 2 - pan * 80,
          ]);

          const [width, height] = sizes[motion === "camera" ? 0 : frame]!;

          const viewport = new WebMercatorViewport({
            longitude,
            latitude,
            width,
            height,
            zoom: initial.zoom + pan * 0.25,
          });

          const [west, south, east, north] = viewport.getBounds();
          const bounds = { west, south, east, north };

          const geometry = rebuild
            ? buildMgrsGrid(updateMgrsGridBounds(bounds), viewport.zoom, bounds)
            : cached;

          const labels = buildMgrsGridLabels(geometry, bounds, layoutFor(viewport));

          if (states.has(frame)) {
            expect(labels, JSON.stringify({ motion, frame, latitude, zoom })).toEqual(
              states.get(frame),
            );
            compared++;
          }

          states.set(frame, labels);
        }
      }
    }

    expect(compared).toBeGreaterThan(0);
  },
);
