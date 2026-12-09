import { Point } from "@ngageoint/grid-js";
import { MGRS, UTM } from "@ngageoint/mgrs-js";
import { describe, expect, it } from "vitest";

import { toMgrs } from "./format-coordinates";
import { getGoToZoom, parseMgrsTarget } from "./go-to-target";

describe("go-to zoom", () => {
  it.each([
    { reference: "32TMT6540247149", currentZoom: 18 },
    { reference: "32TMT64", currentZoom: 8 },
    { reference: "33XUG", currentZoom: 2 },
  ])("does not zoom in to $reference from zoom $currentZoom", ({ reference, currentZoom }) => {
    const target = parseMgrsTarget(reference)!;

    expect(getGoToZoom(target, currentZoom, { width: 317, height: 463 })).toBeUndefined();
  });

  it.each([
    { reference: "32TMT", width: 1117, height: 811, zoom: 8.732340743 },
    { reference: "32TMT", width: 317, height: 463, zoom: 7.369509699 },
    { reference: "33XUG", width: 1117, height: 811, zoom: 6.982999892 },
    { reference: "33XUG", width: 317, height: 463, zoom: 6.174310171 },
  ])("zooms out to fit $reference in $width×$height", ({ reference, width, height, zoom }) => {
    const target = parseMgrsTarget(reference)!;

    expect(getGoToZoom(target, 18, { width, height })).toBeCloseTo(zoom, 7);
  });
});

const NORWAY = { west: 3, south: 56, east: 12, north: 64 };
const SVALBARD_EAST = { west: 9, south: 72, east: 21, north: 84 };
const SVALBARD_WEST = { west: 0, south: 72, east: 9, north: 84 };

describe("clipped MGRS targets", () => {
  it.each([
    { reference: "32VJM", zone: 32, extent: NORWAY, easting: 100_000, northing: 6_600_000 },
    { reference: "33XUG", zone: 33, extent: SVALBARD_EAST, easting: 300_000, northing: 8_600_000 },
    { reference: "31XFG", zone: 31, extent: SVALBARD_WEST, easting: 600_000, northing: 8_600_000 },
    {
      reference: "33XUG6391",
      zone: 33,
      extent: SVALBARD_EAST,
      easting: 363_000,
      northing: 8_691_000,
    },
    {
      reference: "31XFG3691",
      zone: 31,
      extent: SVALBARD_WEST,
      easting: 636_000,
      northing: 8_691_000,
    },
    {
      reference: "33XUG6365291543",
      zone: 33,
      extent: SVALBARD_EAST,
      easting: 363_652,
      northing: 8_691_543,
    },
    {
      reference: "31XFG3634791543",
      zone: 31,
      extent: SVALBARD_WEST,
      easting: 636_347,
      northing: 8_691_543,
    },
    { reference: "32VKS", zone: 32, extent: NORWAY, easting: 200_000, northing: 7_100_000 },
    { reference: "33XTV", zone: 33, extent: SVALBARD_EAST, easting: 200_000, northing: 7_900_000 },
  ])(
    "keeps $reference and its fit bounds inside the clipped cell",
    ({ reference, zone, extent, easting, northing }) => {
      const target = parseMgrsTarget(reference)!;
      const size = MGRS.precision(reference);

      expect(MGRS.parse(toMgrs(target.lat, target.lng)).coordinate(size)).toBe(reference);
      expect(target.lat).toBeGreaterThan(extent.south);
      expect(target.lat).toBeLessThan(extent.north);
      expect(target.lng).toBeGreaterThan(extent.west);
      expect(target.lng).toBeLessThan(extent.east);
      expect(target.bounds).toHaveLength(4);
      expect(target.bounds!.some(({ lng }) => lng === 3 || lng === 9)).toBe(true);

      for (const point of target.bounds!) {
        expect(point.lat).toBeGreaterThanOrEqual(extent.south);
        expect(point.lat).toBeLessThanOrEqual(extent.north);
        expect(point.lng).toBeGreaterThanOrEqual(extent.west);
        expect(point.lng).toBeLessThanOrEqual(extent.east);
        const projected = UTM.from(Point.degrees(point.lng, point.lat), zone);
        expect(projected.getEasting()).toBeGreaterThanOrEqual(easting - 0.1);
        expect(projected.getEasting()).toBeLessThanOrEqual(easting + size + 0.1);
        expect(projected.getNorthing()).toBeGreaterThanOrEqual(northing - 0.1);
        expect(projected.getNorthing()).toBeLessThanOrEqual(northing + size + 0.1);
      }
    },
  );
});

describe("MGRS round trip", () => {
  it.each([
    { lat: 64.0001, lng: 8.0 },
    { lat: 64.0004, lng: 14.2 },
    { lat: 64.3, lng: 8.0 },
    { lat: -63.9999, lng: 12.0 },
    { lat: 52.691, lng: -180 },
    { lat: -5.783, lng: -180 },
    { lat: -51.3999, lng: 6 },
  ])("goes back to the reference shown for $lat, $lng", ({ lat, lng }) => {
    const target = parseMgrsTarget(toMgrs(lat, lng));

    expect(target).not.toBeNull();
    expect(target!.lat).toBeCloseTo(lat, 4);
    expect(target!.lng).toBeCloseTo(lng, 4);
  });
});
