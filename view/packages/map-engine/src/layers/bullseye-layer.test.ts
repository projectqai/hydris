import type { Feature, Geometry } from "geojson";
import { describe, expect, it } from "vitest";

import { createBullseyeLayers } from "./bullseye-layer";

const linesOf = (feature: Feature<Geometry>): number[][][] => {
  if (feature.geometry.type === "Polygon") return feature.geometry.coordinates;

  return feature.geometry.type === "LineString" ? [feature.geometry.coordinates] : [];
};

const longestStep = (features: Feature<Geometry>[]) =>
  Math.max(
    ...features
      .flatMap(linesOf)
      .flatMap((line) =>
        line.slice(1).map((point, index) => Math.abs((point[0] ?? 0) - (line[index]?.[0] ?? 0))),
      ),
  );

describe("createBullseyeLayers across the antimeridian", () => {
  const { layers } = createBullseyeLayers({
    center: { lat: -19.3, lng: 179.9 },
    scaleBarDistanceM: 100_000,
    metersPerPx: 1_000,
    viewportWidth: 940,
    viewportHeight: 930,
  });

  // SAFETY: the ring and spoke layers take arrays of GeoJSON features as their data.
  const dataOf = (id: string) =>
    (layers.find((layer) => layer.id === id)?.props.data ?? []) as Feature<Geometry>[];

  it("draws every ring the short way round", () => {
    expect(longestStep(dataOf("bullseye-rings"))).toBeLessThan(180);
  });

  it("draws every spoke the short way round", () => {
    expect(longestStep(dataOf("bullseye-spokes"))).toBeLessThan(180);
  });
});
