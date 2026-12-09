import { Point } from "@ngageoint/grid-js";
import { GridType, MGRS } from "@ngageoint/mgrs-js";

import { parseMgrsTarget } from "./go-to-target";

function parseStrictNumber(value: string): number {
  return value.trim() === "" ? NaN : Number(value);
}

export function parseCoord(value: string, min: number, max: number): number | null {
  const n = parseStrictNumber(value);

  return Number.isFinite(n) && n >= min && n <= max ? n : null;
}

export function parseAltitude(value: string): number | null {
  const n = parseStrictNumber(value);

  return Number.isFinite(n) ? n : null;
}

function splitCoords(value: string): { lat: string; lng: string; alt?: string } | null {
  const parts = value.split(/[\s,]+/).filter(Boolean);

  if (parts.length !== 2 && parts.length !== 3) return null;

  if (parseCoord(parts[0]!, -90, 90) == null || parseCoord(parts[1]!, -180, 180) == null) {
    return null;
  }

  if (parts.length === 3 && parseAltitude(parts[2]!) == null) return null;

  return { lat: parts[0]!, lng: parts[1]!, alt: parts[2] };
}

export function parseMgrs(value: string): { lat: number; lng: number } | null {
  const target = parseMgrsTarget(value);

  return target ? { lat: target.lat, lng: target.lng } : null;
}

export function createCoordinateChangeHandler({
  setMode,
  setLat,
  setLng,
  setMgrs,
  setAlt,
}: {
  setMode: (mode: "latlng" | "mgrs") => void;
  setLat: (value: string) => void;
  setLng: (value: string) => void;
  setMgrs: (value: string) => void;
  setAlt?: (value: string) => void;
}) {
  return (value: string, field: "lat" | "lng" | "mgrs") => {
    const pastedLatLng = splitCoords(value);

    if (pastedLatLng) {
      setMode("latlng");
      setLat(pastedLatLng.lat);
      setLng(pastedLatLng.lng);

      if (pastedLatLng.alt !== undefined) setAlt?.(pastedLatLng.alt);

      return;
    }

    const pastedMgrs = field !== "mgrs" && parseMgrs(value) != null;

    if (pastedMgrs) {
      setMode("mgrs");
      setMgrs(value);

      return;
    }

    if (field === "lat") setLat(value);
    else if (field === "lng") setLng(value);
    else setMgrs(value);
  };
}

export function formatMgrs(value: string): string {
  return value
    .replace(/\s+/g, "")
    .toUpperCase()
    .replace(
      /^(\d{1,2}[A-Z])([A-Z]{2})?(\d*)$/,
      (_match: string, zone: string, square: string | undefined, digits: string) =>
        [zone, square, digits.slice(0, digits.length / 2), digits.slice(digits.length / 2)]
          .filter(Boolean)
          .join(" "),
    );
}

export function formatCoordinate(value: number, type: "lat" | "lon"): string {
  const [positive, negative] = type === "lat" ? ["N", "S"] : ["E", "W"];
  const direction = value >= 0 ? positive : negative;

  return `${Math.abs(value).toFixed(6)}° ${direction}`;
}

export function formatCoordinateCopyValue(
  lat: number,
  lng: number,
  altitude?: number | null,
): string {
  const position = `${lat.toFixed(6)}, ${lng.toFixed(6)}`;

  if (altitude == null) return position;

  return `${position}, ${Math.round(altitude)}`;
}

export function toMgrs(lat: number, lng: number, precision = GridType.METER): string {
  if (lat < -80 || lat > 84) return "";

  try {
    return MGRS.from(Point.degrees(lng, lat)).coordinate(precision);
  } catch {
    return "";
  }
}
