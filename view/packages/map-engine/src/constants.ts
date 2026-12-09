import type { ActiveSensorSector, Affiliation, BaseLayer, CircleSector } from "./types";

export const AFFILIATION_COLORS_RGB: Record<Affiliation, [number, number, number]> = {
  blue: [59, 130, 246],
  red: [205, 24, 24],
  neutral: [61, 141, 122],
  unknown: [247, 239, 129],
  unclassified: [156, 163, 175],
};

function rgbToHex([r, g, b]: [number, number, number]): string {
  return `#${((1 << 24) | (r << 16) | (g << 8) | b).toString(16).slice(1).toUpperCase()}`;
}

export const AFFILIATION_COLORS_HEX: Record<Affiliation, string> = Object.fromEntries(
  Object.entries(AFFILIATION_COLORS_RGB).map(([k, v]) => [k, rgbToHex(v)]),
) as Record<Affiliation, string>;

export const ICON_SIZE = 32;

// under this a range and bearing is shorter than its own markers, so only its total is worth drawing
export const RB_MIN_EXTENT_PX = 60;

export const DEFAULT_POSITION = { lat: 52.3667, lng: 13.5033, zoom: 13 } as const;

// dark/street are MapLibre vector style URLs (OpenFreeMap: keyless, no usage
// limits); satellite is a raster tile URL template.
export const BASE_LAYER_SOURCES: Record<
  BaseLayer,
  { url: string; attribution: string; maxZoom: number }
> = {
  dark: {
    url: "https://tiles.openfreemap.org/styles/dark",
    attribution: "© OpenStreetMap contributors © OpenMapTiles © OpenFreeMap",
    maxZoom: 20,
  },
  satellite: {
    url: "https://server.arcgisonline.com/ArcGIS/rest/services/World_Imagery/MapServer/tile/{z}/{y}/{x}",
    attribution: "© Esri",
    maxZoom: 19,
  },
  street: {
    url: "https://tiles.openfreemap.org/styles/liberty",
    attribution: "© OpenStreetMap contributors © OpenMapTiles © OpenFreeMap",
    maxZoom: 20,
  },
};

export const isBaseLayer = (s: string): s is BaseLayer => Object.hasOwn(BASE_LAYER_SOURCES, s);

export const ATTRIBUTIONS: Record<BaseLayer, string> = {
  dark: `MapLibre | ${BASE_LAYER_SOURCES.dark.attribution}`,
  satellite: `MapLibre | ${BASE_LAYER_SOURCES.satellite.attribution}`,
  street: `MapLibre | ${BASE_LAYER_SOURCES.street.attribution}`,
};

export const SensorSectors: Array<CircleSector<ActiveSensorSector>> = [
  { label: "north", start: -22.5, end: 22.5 },
  { label: "north-east", start: 22.5, end: 67.5 },
  { label: "east", start: 67.5, end: 112.5 },
  { label: "south-east", start: 112.5, end: 157.5 },
  { label: "south", start: 157.5, end: 202.5 },
  { label: "south-west", start: 202.5, end: 247.5 },
  { label: "west", start: 247.5, end: 292.5 },
  { label: "north-west", start: 292.5, end: 337.5 },
];
