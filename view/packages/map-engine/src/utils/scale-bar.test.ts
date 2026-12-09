import { LngLat } from "maplibre-gl";
import { describe, expect, it } from "vitest";

import { groundMetersPerPx } from "./scale-bar";

const WGS84_A = 6378137;
const WGS84_E2 = 0.00669437999014;
const WORLD_PX_AT_ZOOM_0 = 512;

// A north-up Web Mercator view, the projection maplibre unprojects with.
function mercatorMap(
  center: { lat: number; lng: number },
  zoom: number,
  width: number,
  height: number,
) {
  const worldPx = WORLD_PX_AT_ZOOM_0 * 2 ** zoom;
  const centerX = ((center.lng + 180) / 360) * worldPx;

  const centerY =
    (0.5 - Math.log(Math.tan(Math.PI / 4 + (center.lat * Math.PI) / 360)) / (2 * Math.PI)) *
    worldPx;

  return {
    unproject: ([x, y]: [number, number]) => {
      const worldX = centerX + x - width / 2;
      const worldY = centerY + y - height / 2;
      const lng = (worldX / worldPx) * 360 - 180;

      const lat =
        (Math.atan(Math.exp((0.5 - worldY / worldPx) * 2 * Math.PI)) * 360) / Math.PI - 90;

      return new LngLat(lng, lat);
    },
  };
}

// Along a parallel the ground distance of one Mercator pixel is the parallel's radius times the pixel's
// longitude span; over a few pixels the geodesic is shorter by far less than the tolerance below.
function parallelMetersPerPx(lat: number, zoom: number): number {
  const phi = (lat * Math.PI) / 180;
  const primeVertical = WGS84_A / Math.sqrt(1 - WGS84_E2 * Math.sin(phi) ** 2);

  return (primeVertical * Math.cos(phi) * 2 * Math.PI) / (WORLD_PX_AT_ZOOM_0 * 2 ** zoom);
}

describe("groundMetersPerPx", () => {
  it.each([
    { lat: 52.5, lng: 13.4, zoom: 12 },
    { lat: 52.5, lng: 13.4, zoom: 20 },
    { lat: -71.3, lng: 37.2, zoom: 22 },
  ])("measures the ground scale at $lat, $lng and zoom $zoom", ({ lat, lng, zoom }) => {
    const map = mercatorMap({ lat, lng }, zoom, 1600, 900);

    const measured = groundMetersPerPx(map, 1600, 900);

    expect(measured / parallelMetersPerPx(lat, zoom)).toBeCloseTo(1, 3);
  });
});
