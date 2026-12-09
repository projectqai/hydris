import { num, str } from "./json-field";

export type LocationResult = {
  place_id: number;
  display_name: string;
  lat: string;
  lon: string;
  // south, north, west, east
  boundingbox?: [string, string, string, string];
};

export async function searchLocations(
  query: string,
  signal: AbortSignal,
): Promise<LocationResult[]> {
  const res = await fetch(
    `https://nominatim.openstreetmap.org/search?format=json&q=${encodeURIComponent(query)}&limit=5`,
    {
      headers: { "User-Agent": "HydrisApp/1.0", Accept: "application/json" },
      signal,
    },
  );

  if (!res.ok) throw new Error(`Search failed: ${res.status}`);

  const body: unknown = await res.json();

  if (!Array.isArray(body)) throw new Error("Search answered without a list of places");

  return body.flatMap((place: unknown) => readLocation(place) ?? []);
}

function readLocation(value: unknown): LocationResult | undefined {
  if (!value || typeof value !== "object") return undefined;

  const place: Partial<Record<keyof LocationResult, unknown>> = value;
  const id = num(place.place_id);
  const name = str(place.display_name);
  const lat = str(place.lat);
  const lon = str(place.lon);

  if (id === undefined || name === undefined || lat === undefined || lon === undefined) {
    return undefined;
  }

  return {
    place_id: id,
    display_name: name,
    lat,
    lon,
    boundingbox: readBoundingBox(place.boundingbox),
  };
}

function readBoundingBox(value: unknown): LocationResult["boundingbox"] {
  if (!Array.isArray(value) || value.length !== 4) return undefined;

  const [south, north, west, east] = value.map(str);

  if (south === undefined || north === undefined || west === undefined || east === undefined) {
    return undefined;
  }

  return [south, north, west, east];
}
