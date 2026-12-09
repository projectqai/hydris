import type { Layer } from "@deck.gl/core";

import { ShapeWorkerClient, type ShapeWorkerResponse } from "../geometry/shape-worker-client";
import { SHAPE_WORKER_CODE } from "../geometry/shape-worker-code";
import { createMarkerBuilder } from "../layers/marker-layers";
import { composePathLayers } from "../layers/path-layer";
import {
  buildDrawnLayers,
  createShapeCollection,
  type DrawnLayers,
  type LayerUi,
  type MapViewport,
} from "./drawn-layers";
import type { Promoted } from "./entity-table";
import type { DrawnState, LayerRenderer } from "./map-engine";

type LayerOverlay = { setProps: (props: { layers: Layer[] }) => void };

type BuildListener = (drawn: DrawnState, layers: DrawnLayers, promoted: Promoted | null) => void;

type MapLayerRenderer = LayerRenderer & {
  setUi: (ui: LayerUi) => void;
  setViewport: (viewport: MapViewport) => void;
  setOverlay: (overlay: LayerOverlay | null) => void;
  // pointer-rate layers, drawing previews and range aim, that must not wait for a commit
  setInteractionLayers: (layers: readonly Layer[]) => void;
  subscribe: (listener: BuildListener) => () => void;
  lastBuild: () => DrawnLayers | null;
  dispose: () => void;
};

type ShapeSampling = {
  // null while shapes are sampled where they are drawn
  client: () => ShapeWorkerClient | null;
  dispose: () => void;
};

const SAMPLED_IN_PLACE: ShapeSampling = { client: () => null, dispose: () => {} };

// Samples curved local shapes off the main thread. Without workers, or after the worker fails, shapes are
// sampled where they are drawn instead.
function startShapeSampling(): ShapeSampling {
  if (typeof Worker === "undefined") return SAMPLED_IN_PLACE;

  const url = URL.createObjectURL(
    new Blob([SHAPE_WORKER_CODE], { type: "application/javascript" }),
  );

  let worker: Worker;

  try {
    worker = new Worker(url);
  } catch (error) {
    URL.revokeObjectURL(url);

    if (!(error instanceof DOMException)) throw error;

    console.warn("Shape worker unavailable; sampling synchronously.", error);

    return SAMPLED_IN_PLACE;
  }

  let client: ShapeWorkerClient | null = new ShapeWorkerClient((request) =>
    worker.postMessage(request),
  );

  const dispose = () => {
    worker.onmessage = null;
    worker.onerror = null;
    worker.onmessageerror = null;
    worker.terminate();
    URL.revokeObjectURL(url);
    client = null;
  };

  worker.onmessage = ({ data }: MessageEvent<ShapeWorkerResponse>) => client?.receive(data);
  worker.onerror = worker.onmessageerror = () => {
    console.warn("Shape worker failed; sampling synchronously.");
    dispose();
  };

  return { client: () => client, dispose };
}

// Turns the engine's drawn state into deck layers, and is the only code that hands deck its layers.
export function createLayerRenderer({
  onAtlasReady,
}: {
  // a symbol new to an atlas finished drawing, so the caller redraws through the engine
  onAtlasReady: () => void;
}): MapLayerRenderer {
  const builder = createMarkerBuilder(onAtlasReady);
  const shapes = createShapeCollection();
  const shapeSampling = startShapeSampling();
  const listeners = new Set<BuildListener>();
  // set by the map before the first delta arrives
  let ui: LayerUi | null = null;
  let viewport: MapViewport = { map: null, width: 0, height: 0 };
  let overlay: LayerOverlay | null = null;
  let last: DrawnLayers | null = null;
  let interaction: readonly Layer[] = [];

  const build = (drawn: DrawnState, promoted: Promoted | null) => {
    if (!ui) return false;

    const built = buildDrawnLayers({
      drawn: drawn.side,
      grouping: drawn.grouping,
      context: drawn.context,
      ui,
      viewport,
      builder,
      shapes: shapes.features(),
      shapeWorker: shapeSampling.client(),
    });

    last = built;

    for (const listener of listeners) listener(drawn, built, promoted);

    return true;
  };

  const publish = () => {
    try {
      overlay?.setProps({ layers: composePathLayers(last?.layers ?? [], interaction) });
    } catch {
      // The map is mid-rebuild after a GL context loss. The next publish sets the layers.
    }
  };

  return {
    commit: (drawn, promoted) => {
      shapes.commit(drawn.side, promoted);

      return build(drawn, promoted);
    },
    redraw: (drawn) => build(drawn, null),
    publish,
    setUi: (next) => {
      ui = next;
    },
    setViewport: (next) => {
      viewport = next;
    },
    setOverlay: (next) => {
      overlay = next;
      publish();
    },
    setInteractionLayers: (layers) => {
      interaction = layers;
      publish();
    },
    subscribe: (listener) => {
      listeners.add(listener);

      return () => listeners.delete(listener);
    },
    lastBuild: () => last,
    dispose: shapeSampling.dispose,
  };
}
