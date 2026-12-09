import { Point } from "@ngageoint/grid-js";
import { GridType, MGRS, UTM } from "@ngageoint/mgrs-js";
import { describe, expect, it } from "vitest";

import {
  formatCoordinate,
  formatCoordinateCopyValue,
  parseMgrs,
  toMgrs,
} from "./format-coordinates";

describe("formatCoordinate", () => {
  it("pads northern latitude to six decimals", () => {
    expect(formatCoordinate(47.3769, "lat")).toBe("47.376900° N");
  });

  it("pads eastern longitude to six decimals", () => {
    expect(formatCoordinate(8.5417, "lon")).toBe("8.541700° E");
  });

  it("preserves southern latitude precision beyond four decimals", () => {
    expect(formatCoordinate(-33.8567894, "lat")).toBe("33.856789° S");
  });

  it("rounds western longitude at the sixth decimal", () => {
    expect(formatCoordinate(-70.1234567, "lon")).toBe("70.123457° W");
  });
});

describe("formatCoordinateCopyValue", () => {
  it("pads plain decimal coordinates to six decimals", () => {
    expect(formatCoordinateCopyValue(47.3769, 8.5417)).toBe("47.376900, 8.541700");
  });

  it("preserves southern and western signs and rounds at six decimals", () => {
    expect(formatCoordinateCopyValue(-33.8567894, -70.1234567)).toBe("-33.856789, -70.123457");
  });

  it("appends a rounded altitude when the entity reports one", () => {
    expect(formatCoordinateCopyValue(-33.8567894, -70.1234567, 1283.62)).toBe(
      "-33.856789, -70.123457, 1284",
    );
  });

  it("appends a negative altitude below the ellipsoid", () => {
    expect(formatCoordinateCopyValue(47.3769, 8.5417, -412.4)).toBe("47.376900, 8.541700, -412");
  });

  it("appends a zero altitude rather than dropping it", () => {
    expect(formatCoordinateCopyValue(47.3769, 8.5417, 0)).toBe("47.376900, 8.541700, 0");
  });

  it("omits the altitude when the entity reports none", () => {
    expect(formatCoordinateCopyValue(47.3769, 8.5417, undefined)).toBe("47.376900, 8.541700");
  });
});

describe("parseMgrs", () => {
  it.each([
    { reference: "32TMT", easting: 450_000, northing: 5_250_000 },
    { reference: "32TMT654471", easting: 465_450, northing: 5_247_150 },
    { reference: "32TMT6540247149", easting: 465_402.5, northing: 5_247_149.5 },
    { reference: "32TMT6500045000", easting: 465_000.5, northing: 5_245_000.5 },
  ])("centres $reference at its typed precision", ({ reference, easting, northing }) => {
    const point = parseMgrs(reference)!;
    const projected = UTM.from(Point.degrees(point.lng, point.lat));

    expect(projected.getEasting()).toBeCloseTo(easting, 1);
    expect(projected.getNorthing()).toBeCloseTo(northing, 1);
    expect(MGRS.parse(toMgrs(point.lat, point.lng)).coordinate(MGRS.precision(reference))).toBe(
      reference,
    );
  });
});

describe("toMgrs", () => {
  it("matches an off-axis zone 56H reference at one-meter precision", () => {
    expect(toMgrs(-33.8568, 151.2153)).toBe("56HLH3490052288");
  });

  it("passes the requested precision through, two digits per axis at 1 km", () => {
    expect(toMgrs(-33.8568, 151.2153, GridType.KILOMETER)).toMatch(/^\d{1,2}[A-Z]{3}\d{4}$/);
  });

  it.each([84.0001, -80.0001, 90])("rejects latitude %s outside the grid", (latitude) => {
    expect(toMgrs(latitude, 23.4567)).toBe("");
  });
});
