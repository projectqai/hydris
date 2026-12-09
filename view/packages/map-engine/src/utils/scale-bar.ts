import { geodesicDistance } from "./geodesy";

// MapLibre's ScaleControl measures across this many CSS pixels.
export const SCALE_BAR_MAX_PX = 100;

type GroundProjection = {
  unproject: (point: [number, number]) => { lat: number; lng: number };
};

export function groundMetersPerPx(map: GroundProjection, width: number, height: number): number {
  const y = height / 2;
  const left = map.unproject([width / 2 - SCALE_BAR_MAX_PX / 2, y]);
  const right = map.unproject([width / 2 + SCALE_BAR_MAX_PX / 2, y]);

  return (
    geodesicDistance(
      { latitude: left.lat, longitude: left.lng },
      { latitude: right.lat, longitude: right.lng },
    ) / SCALE_BAR_MAX_PX
  );
}
