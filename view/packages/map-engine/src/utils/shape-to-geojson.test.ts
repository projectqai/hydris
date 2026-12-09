import { describe, expect, it } from "vitest";

import type { ShapeFeature } from "../types";
import { circleToPolygon } from "./geodesic-circle";
import { shapeToFeatures } from "./shape-to-geojson";

describe("shapeToFeatures", () => {
  it("maps a polyline to a GeoJSON LineString", () => {
    const [feature] = shapeToFeatures(
      "open",
      {
        type: "polyline",
        points: [
          { lat: 48.7, lng: -1.8 },
          { lat: 50.4, lng: 0.2 },
          { lat: 49.1, lng: 2.6 },
        ],
      },
      "unclassified",
      true,
    );

    expect(feature?.geometry.type).toBe("LineString");
  });
});

describe("shapeToFeatures, polygons with holes across the antimeridian", () => {
  const ringsOf = (feature: ShapeFeature): number[][][] => {
    if (feature.geometry.type === "Polygon") return feature.geometry.coordinates;

    return feature.geometry.type === "LineString" ? [feature.geometry.coordinates] : [];
  };

  const longestStep = (features: ShapeFeature[]) =>
    Math.max(
      ...features
        .flatMap(ringsOf)
        .flatMap((ring) =>
          ring.slice(1).map((point, index) => Math.abs((point[0] ?? 0) - (ring[index]?.[0] ?? 0))),
        ),
    );

  const fillsOf = (features: ShapeFeature[]) =>
    features.filter((feature) => feature.geometry.type === "Polygon");

  const sideOf = (feature: ShapeFeature) => Math.sign(ringsOf(feature)[0]?.[1]?.[0] ?? 0);

  it("keeps a hole on one side inside the fill on that side", () => {
    const features = shapeToFeatures(
      "seam-holed",
      {
        type: "polygon",
        outer: [
          { lat: -16.2, lng: 179.3 },
          { lat: -16.4, lng: -179.4 },
          { lat: -17.3, lng: -179.6 },
          { lat: -17.1, lng: 179.2 },
          { lat: -16.2, lng: 179.3 },
        ],
        holes: [
          [
            { lat: -16.6, lng: 179.6 },
            { lat: -16.7, lng: 179.9 },
            { lat: -16.9, lng: 179.7 },
            { lat: -16.6, lng: 179.6 },
          ],
        ],
      },
      "unknown",
    );

    expect(longestStep(features), "no edge runs the long way round").toBeLessThan(180);
    expect(
      fillsOf(features).map((fill) => [sideOf(fill), ringsOf(fill).length]),
      "the east fill carries the hole, the west fill has none",
    ).toEqual(
      expect.arrayContaining([
        [1, 2],
        [-1, 1],
      ]),
    );

    const holeOutline = features.find(
      (feature) =>
        feature.geometry.type === "LineString" &&
        feature.geometry.coordinates.every(
          ([lng = 0, lat = 0]) => lng >= 179.6 && lng <= 179.9 && lat >= -16.9 && lat <= -16.6,
        ),
    );

    expect(holeOutline, "the hole keeps its outline").toBeDefined();
  });

  it("splits a hole that crosses too, one piece per side", () => {
    const features = shapeToFeatures(
      "seam-annulus",
      circleToPolygon({ lat: -17.4, lng: 179.9 }, 60_000, 20_000),
      "unknown",
    );

    expect(longestStep(features), "no edge runs the long way round").toBeLessThan(180);
    expect(fillsOf(features).map((fill) => [sideOf(fill), ringsOf(fill).length])).toEqual(
      expect.arrayContaining([
        [1, 2],
        [-1, 2],
      ]),
    );
  });
});
