import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

import { drawingPreviewFeatures } from "../geometry/drawing-preview";
import type { ShapeWorkerRequest, ShapeWorkerResponse } from "../geometry/shape-worker-client";
import type { LayerPath, PathLayerData } from "../layers/path-logic";
import * as geojson from "../utils/shape-to-geojson";
import type { LayerUi } from "./drawn-layers";
import { createLayerRenderer } from "./layer-renderer";
import { createMapEngine } from "./map-engine";

type FakeWorker = {
  onmessage: ((event: MessageEvent<ShapeWorkerResponse>) => void) | null;
  onerror: (() => void) | null;
  onmessageerror: (() => void) | null;
  postMessage: ReturnType<typeof vi.fn<(request: ShapeWorkerRequest) => void>>;
  terminate: ReturnType<typeof vi.fn>;
};

const worker: FakeWorker = {
  onmessage: null,
  onerror: null,
  onmessageerror: null,
  postMessage: vi.fn(),
  terminate: vi.fn(),
};

// the symbol atlas draws on a canvas, which this environment stands in for
const canvas = { getContext: () => ({ clearRect() {}, drawImage() {}, getImageData: () => ({}) }) };

const fixture: LayerPath = {
  id: "outline",
  kind: "rb-circle",
  rings: 3,
  vertices: [
    { lat: 70, lng: 19 },
    { lat: 70.4, lng: 21.7 },
  ].map((position, sourceIndex) => ({
    position,
    sourceIndex,
    pathId: "outline",
    anchored: false,
    unresolved: false,
  })),
  segments: [],
  totals: [],
  closed: true,
  verticesWhenLocked: false,
};

const viewport = { west: -34, east: 76, south: 51, north: 84 };

const UI: LayerUi = {
  filter: {
    tracks: { blue: true, red: true, neutral: true, unknown: true, unclassified: true },
    sensors: {},
  },
  coverageVisible: false,
  shapesVisible: true,
  trackHistoryVisible: false,
  zoom: 0,
  samplingViewport: viewport,
  baseLayer: "dark",
  colorScheme: "dark",
  fontLoaded: true,
  gridLayers: [],
  gridLabelLayers: [],
  pickable: true,
  placementActive: false,
  editablePathId: null,
  bullseyeCenter: null,
  overlapOffsets: null,
  openAssemblyId: null,
  buildPathData: () => null,
  onEntityClick: () => true,
  onClusterClick: () => true,
  onOverlapSpread: () => {},
  onAssemblyExpand: () => {},
  onShapeClick: () => true,
  onPathClick: () => true,
};

let handleMessage: (event: MessageEvent<ShapeWorkerRequest>) => void;
const postMessage = vi.fn<(response: ShapeWorkerResponse) => void>();

type Layer = { id: string; props: { data?: unknown } };

type ShapeRow = { geometry: unknown; properties: { id: string } };

// an empty engine drives the real renderer, whose paths come from the UI alone
function startMap(data: PathLayerData) {
  const published: Layer[][] = [];
  const renderer = createLayerRenderer({ onAtlasReady: () => {} });

  const engine = createMapEngine({
    renderer,
    onDrawn: () => {},
    onDeltaFailed: () => {},
    createClusterWorker: () => ({ post: () => {}, dispose: () => {} }),
  });

  renderer.setOverlay({ setProps: ({ layers }) => published.push(layers) });

  // the shape rows the build drew for the fixture path
  const draw = (ui: Partial<LayerUi>) => {
    renderer.setUi({ ...UI, buildPathData: () => data, ...ui });
    engine.redraw();

    const shapes = published.at(-1)!.find((layer) => layer.id === "shapes");
    // SAFETY: the renderer publishes deck layers; the shape layer's rows are shape features
    const rows = (shapes?.props.data ?? []) as ShapeRow[];

    return rows.filter((row) => row.properties.id === fixture.id);
  };

  return { renderer, draw, publishes: () => published.length };
}

beforeAll(async () => {
  vi.stubGlobal("addEventListener", (type: string, handler: typeof handleMessage) => {
    expect(type).toBe("message");
    handleMessage = handler;
  });
  await import("../geometry/shape-worker");
});

beforeEach(() => {
  worker.onmessage = null;
  worker.postMessage.mockClear();
  worker.terminate.mockClear();
  postMessage.mockClear();
  vi.stubGlobal("document", { createElement: () => canvas });
  vi.stubGlobal("postMessage", postMessage);
  vi.stubGlobal(
    "Worker",
    vi.fn(function () {
      return worker;
    }),
  );
  vi.spyOn(URL, "createObjectURL").mockReturnValue("blob:shape-worker-test");
  vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => {});
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("shape sampling", () => {
  it("prefetches only the next bucket and draws worker geometry from a later build without publishing on arrival", () => {
    const path = structuredClone(fixture);

    const data: PathLayerData = {
      paths: [path, { ...path, id: "editing" }, { ...path, id: "drawing" }],
      drawingId: "drawing",
    };

    const fallback = drawingPreviewFeatures({ path, zoom: 6.3, viewport });
    const map = startMap(data);

    map.draw({ zoom: 6.3, editablePathId: "editing" });

    expect(worker.postMessage).toHaveBeenCalledOnce();

    const request = worker.postMessage.mock.calls[0]![0];

    expect(request.zoom).toBe(8);
    expect(request.viewport).toBe(viewport);
    expect(request.paths.map(({ id }) => id)).toEqual(["outline"]);

    handleMessage(new MessageEvent("message", { data: structuredClone(request) }));
    expect(postMessage).toHaveBeenCalledOnce();

    const reply = structuredClone(postMessage.mock.calls[0]![0]);
    const publishes = map.publishes();

    expect(reply.features[0]).not.toEqual(fallback);
    worker.onmessage?.(new MessageEvent("message", { data: { ...reply, id: request.id - 1 } }));
    worker.onmessage?.(new MessageEvent("message", { data: { ...reply, offset: -1 } }));
    worker.onmessage?.(new MessageEvent("message", { data: reply }));
    expect(map.publishes(), "an arriving answer draws nothing by itself").toBe(publishes);

    // a build in the same bucket still draws current geometry, not the finer prefetch
    const current = map.draw({ zoom: 6.7, editablePathId: "editing" });

    expect(current[0]!.geometry).toBe(fallback[0]!.geometry);
    expect(worker.postMessage).toHaveBeenCalledOnce();

    // a new ceil bucket draws the worker's geometry, and a centred zoom-in fits the old bounds
    const nextViewport = { west: -24, east: 66, south: 54, north: 81 };
    const outlineOnly = () => ({ paths: [path], drawingId: null });
    const convert = vi.spyOn(geojson, "shapeToFeatures");

    const next = map.draw({
      zoom: 7.2,
      samplingViewport: nextViewport,
      buildPathData: outlineOnly,
    });

    expect(convert).not.toHaveBeenCalled();
    expect(next.length).toBeGreaterThan(1);
    next.forEach((feature, index) => {
      expect(feature.geometry).toBe(reply.features[0]![index]!.geometry);
      expect(feature.geometry).not.toBe(fallback[index]!.geometry);
    });
    expect(worker.postMessage.mock.calls.map(([sent]) => sent.zoom)).toEqual([8, 9]);

    const retained = map.draw({
      zoom: 7.2,
      samplingViewport: nextViewport,
      buildPathData: outlineOnly,
    });

    expect(convert).not.toHaveBeenCalled();
    retained.forEach((feature, index) => expect(feature.geometry).toBe(next[index]!.geometry));

    map.renderer.dispose();
    expect(worker.terminate).toHaveBeenCalledOnce();
    expect(URL.revokeObjectURL).toHaveBeenCalledWith("blob:shape-worker-test");
    expect(worker.onmessage).toBeNull();
  });

  it.each(["unavailable", "creation-error", "error", "message-error"])(
    "samples in place without publishing when the worker is %s",
    (failure) => {
      if (failure === "unavailable") vi.stubGlobal("Worker", undefined);

      if (failure === "creation-error") {
        vi.stubGlobal(
          "Worker",
          vi.fn(function () {
            throw new DOMException("Worker blocked", "SecurityError");
          }),
        );
      }

      vi.spyOn(console, "warn").mockImplementation(() => {});

      const path = structuredClone(fixture);
      const map = startMap({ paths: [path], drawingId: null });

      map.draw({ zoom: 6.3 });

      const publishes = map.publishes();

      if (failure === "error") worker.onerror?.();

      if (failure === "message-error") worker.onmessageerror?.();

      expect(map.publishes(), "a failing worker draws nothing by itself").toBe(publishes);

      const convert = vi.spyOn(geojson, "shapeToFeatures");
      const drawn = map.draw({ zoom: 7.1 });

      expect(convert).toHaveBeenCalledOnce();
      expect(drawn.length).toBeGreaterThan(1);

      if (failure !== "unavailable") {
        expect(URL.revokeObjectURL).toHaveBeenCalledWith("blob:shape-worker-test");
      }

      if (failure === "error" || failure === "message-error") {
        expect(worker.terminate).toHaveBeenCalledOnce();
        expect(worker.onmessage).toBeNull();
      }
    },
  );
});
