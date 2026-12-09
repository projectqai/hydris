import { afterAll, beforeAll, expect, it, vi } from "vitest";

import type { EntityData } from "../types";
import { renderMarkers } from "./drawn-markers-fixture";

// the symbol atlas draws on a canvas; symbol images load on the next microtask unless a test holds them
let held: (() => void)[] | null = null;

beforeAll(() => {
  const ctx = { clearRect() {}, drawImage() {}, getImageData: () => ({ data: [] }) };

  vi.spyOn(console, "warn").mockImplementation(() => {});
  vi.stubGlobal("document", { createElement: () => ({ getContext: () => ctx }) });
  vi.stubGlobal("Image", function loadingImage() {
    const image = {
      onload: () => {},
      set src(_source: string) {
        if (held) held.push(() => image.onload());
        else queueMicrotask(() => image.onload());
      },
    };

    return image;
  });
});

afterAll(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("redraws a marker only its selection shows once its new symbol is drawn", async () => {
  const hiddenCam: EntityData = {
    id: "hidden.cam",
    position: { lat: 61.33, lng: 9.31 },
    symbol: "SHGPUSR---",
    affiliation: "red",
  };

  const redraw = vi.fn();
  renderMarkers(
    [hiddenCam],
    { selectedId: "hidden.cam", tracks: { red: false }, zoom: 9.4 },
    redraw,
  );
  await new Promise((resolve) => setTimeout(resolve, 0));

  expect(redraw).toHaveBeenCalled();
});

it("redraws a marker only its selection shows when a new cluster symbol loads in the same build", () => {
  const cams: EntityData[] = [9.21, 9.2102, 9.2104, 9.2106, 9.2108].map((lng, i) => ({
    id: `cam${i}`,
    position: { lat: 61.31, lng },
    symbol: "SFGPUSR---",
    affiliation: "blue",
  }));

  const hiddenTruck: EntityData = {
    id: "hidden.truck",
    position: { lat: 61.33, lng: 9.31 },
    symbol: "SHGPEVC---",
    affiliation: "red",
  };

  held = [];
  const redraw = vi.fn();
  renderMarkers(
    [...cams, hiddenTruck],
    { selectedId: "hidden.truck", tracks: { red: false }, zoom: 13.4 },
    redraw,
  );

  const loads = held;
  held = null;

  expect(loads.length, "a cluster symbol and the selected symbol start loading").toBeGreaterThan(1);

  for (const load of loads.slice(0, -1)) load();

  const beforeSelectedSymbol = redraw.mock.calls.length;
  loads.at(-1)!();

  expect(redraw.mock.calls.length).toBeGreaterThan(beforeSelectedSymbol);
});
