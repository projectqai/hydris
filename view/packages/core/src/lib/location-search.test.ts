import { afterEach, describe, expect, it, vi } from "vitest";

import { searchLocations } from "./location-search";

function answer(body: unknown) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => Response.json(body)),
  );
}

const MUNICH = {
  place_id: 4217,
  display_name: "Munich, Bavaria, Germany",
  lat: "48.1371",
  lon: "11.5754",
  boundingbox: ["47.9", "48.2", "11.3", "11.7"],
};

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("searchLocations", () => {
  it("fails when the service answers with something other than a list", async () => {
    answer({ error: "Unable to geocode" });

    await expect(searchLocations("munich", new AbortController().signal)).rejects.toThrow(
      /list of places/,
    );
  });

  it("keeps only the places that carry a name and a position", async () => {
    answer([MUNICH, { place_id: 9, display_name: "No position" }, "Berlin"]);

    await expect(searchLocations("munich", new AbortController().signal)).resolves.toEqual([
      MUNICH,
    ]);
  });

  it("drops a bounding box that is not four values", async () => {
    answer([{ ...MUNICH, boundingbox: [...MUNICH.boundingbox, "12.0"] }]);

    const [place] = await searchLocations("munich", new AbortController().signal);

    expect(place?.boundingbox).toBeUndefined();
  });
});
