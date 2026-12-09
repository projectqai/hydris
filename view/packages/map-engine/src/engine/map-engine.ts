import type { Affiliation } from "../types";
import { AFFILIATION_NAME, type ClusterAnswer } from "./cluster-logic";
import type { ClusterWorkerClient, ClusterWorkerEvents } from "./cluster-worker-client";
import {
  createEntityTable,
  type DrawnSide,
  type InputVersion,
  type Promoted,
} from "./entity-table";
import type { Json } from "./json";
import { type MapDelta, parseMapDelta, type WireDelta } from "./map-delta";
import {
  answerBySlot,
  buildClusterRequest,
  type Grouping,
  groupingRule,
  type InstalledAnswer,
  type MarkerContext,
  type PendingRequest,
  sameIds,
} from "./marker-grouping";

export type DeltaSeq = number;

export type DrawnState = { side: DrawnSide; grouping: Grouping; context: MarkerContext };

// builds the layers from drawn state, and its commit and redraw return true when a layer changed
export type LayerRenderer = {
  commit: (drawn: DrawnState, promoted: Promoted) => boolean;
  // a UI-only change or a camera move, from drawn state alone
  redraw: (drawn: DrawnState) => boolean;
  publish: () => void;
};

// the cluster inputs React owns, all but whether detections show, which comes with the data's view
type MarkerUi = {
  tracks: Record<Affiliation, boolean>;
  shapesVisible: boolean;
  clusteringEnabled: boolean;
  unclusteredIds: ReadonlySet<string>;
};

type MapEngineOptions = {
  renderer: LayerRenderer;
  // after deck drew the commit holding this seq, or at once when it changed nothing drawn. Called last in the
  // engine operation, after the ack slot is cleared, because on web it pushes the next delta synchronously.
  onDrawn: (seq: DeltaSeq) => void;
  // a delta the map cannot read is dropped, and the caller rebuilds the map from its store
  onDeltaFailed: (seq: DeltaSeq) => void;
  createClusterWorker: (events: ClusterWorkerEvents) => ClusterWorkerClient;
};

export type MapEngine = {
  applyDelta: (json: Json<WireDelta>, seq: DeltaSeq) => void;
  setMarkerUi: (ui: MarkerUi) => void;
  setIntegerZoom: (integerZoom: number) => void;
  // never promotes and never acks
  redraw: () => void;
  onAfterRender: () => void;
  drawn: () => DrawnState;
  dispose: () => void;
};

const NO_IDS: ReadonlySet<string> = new Set();

// a delta larger than this applies one slice per task, so a large rebuild never holds a frame
const SLICE_SIZE = 2000;

type Slice = { delta: MapDelta; last: boolean };

// Only the first slice removes, and only the last carries the view. Every slice before the last holds the
// commit as an unfinished chunk would.
function* slicesOf(delta: MapDelta): Generator<Slice> {
  const { upserts } = delta;

  if (upserts.length <= SLICE_SIZE) {
    yield { delta, last: true };

    return;
  }

  for (let start = 0; start < upserts.length; start += SLICE_SIZE) {
    const last = start + SLICE_SIZE >= upserts.length;

    yield {
      last,
      delta: {
        upserts: upserts.slice(start, start + SLICE_SIZE),
        removed: start === 0 ? delta.removed : [],
        geoChanged: delta.geoChanged,
        fullRebuild: start === 0 && delta.fullRebuild,
        view: last ? delta.view : null,
        more: last ? delta.more : true,
      },
    };
  }
}

const ALL_TRACKS: Record<Affiliation, boolean> = {
  blue: true,
  red: true,
  neutral: true,
  unknown: true,
  unclassified: true,
};

function sameContext(a: MarkerContext, b: MarkerContext): boolean {
  return (
    AFFILIATION_NAME.every((affiliation) => a.tracks[affiliation] === b.tracks[affiliation]) &&
    a.shapesVisible === b.shapesVisible &&
    a.detectionsVisible === b.detectionsVisible &&
    a.clusteringEnabled === b.clusteringEnabled &&
    sameIds(a.unclusteredIds, b.unclusteredIds)
  );
}

export function createMapEngine(options: MapEngineOptions): MapEngine {
  const table = createEntityTable();
  const { latest } = table;

  let markerUi: MarkerUi = {
    tracks: ALL_TRACKS,
    shapesVisible: true,
    clusteringEnabled: true,
    unclusteredIds: NO_IDS,
  };

  const latestContext = (): MarkerContext => ({
    tracks: markerUi.tracks,
    shapesVisible: markerUi.shapesVisible,
    detectionsVisible: latest.view.detectionsVisible,
    clusteringEnabled: markerUi.clusteringEnabled,
    unclusteredIds: markerUi.unclusteredIds,
  });

  let integerZoom = 0;
  let workerUp = true;
  // replaced only by a commit
  let grouping: Grouping = { kind: "none", reason: "worker-down" };
  let drawnContext = latestContext();
  // An answer for the latest input version that is not drawn yet. The engine drops any other answer on arrival.
  let readyAnswer: InstalledAnswer | null = null;
  let inFlight: PendingRequest | null = null;
  // The newest seq received and not acked. The pusher ignores acks for other seqs, so this one also covers a
  // seq its lost-ack timeout already moved past.
  let pendingSeq: DeltaSeq | null = null;
  let ackOnNextDraw: DeltaSeq | null = null;

  const drawnState = (): DrawnState => ({ side: table.drawn, grouping, context: drawnContext });

  const answerExists = (version: InputVersion) =>
    (grouping.kind === "clusters" &&
      grouping.answer.version === version &&
      grouping.answer.zoom === integerZoom) ||
    (readyAnswer?.version === version && readyAnswer.zoom === integerZoom) ||
    (inFlight?.version === version && inFlight.zoom === integerZoom);

  // Owed while no answer exists or is coming for the latest inputs at this zoom. It compares versions, not
  // flags, so a dropped answer always leads to a new request.
  const requestIfOwed = () => {
    if (inFlight || table.chunkPending()) return;

    const rule = groupingRule(markerUi.clusteringEnabled, integerZoom, workerUp);

    if (rule.kind === "none" || answerExists(latest.inputVersion)) return;

    const { request, pending } = buildClusterRequest(latest, latestContext(), integerZoom);

    inFlight = pending;
    worker.post(request);
  };

  // clears the slot before calling out, since the drawn callback can push the next delta synchronously
  const ack = (seq: DeltaSeq) => {
    if (ackOnNextDraw === seq) ackOnNextDraw = null;

    options.onDrawn(seq);
  };

  const publishAndAck = (anyLayer: boolean) => {
    if (anyLayer) options.renderer.publish();

    const seq = pendingSeq;
    pendingSeq = null;

    if (seq === null) return;

    if (anyLayer) ackOnNextDraw = seq;
    else ack(seq);
  };

  // The only writer of drawn state. It runs when no chunked build is open and the grouping to draw pairs with
  // the latest inputs: no clusters by rule, or an answer for the latest input version. Otherwise it waits for
  // the owed answer.
  const commit = () => {
    if (table.chunkPending()) return;

    const rule = groupingRule(markerUi.clusteringEnabled, integerZoom, workerUp);
    let next: Grouping;

    if (rule.kind === "none") {
      next = grouping.kind === "none" && grouping.reason === rule.reason ? grouping : rule;
    } else if (readyAnswer) {
      next = { kind: "clusters", answer: readyAnswer };
    } else if (grouping.kind === "clusters" && grouping.answer.version === latest.inputVersion) {
      next = grouping;
    } else {
      return;
    }

    const regrouped = next !== grouping || !sameContext(drawnContext, latestContext());

    if (!table.hasStaged() && !regrouped) {
      publishAndAck(false);

      return;
    }

    const promoted = table.promote();
    grouping = next;
    readyAnswer = null;
    drawnContext = latestContext();

    publishAndAck(options.renderer.commit(drawnState(), promoted));
  };

  const onAnswer = (answer: ClusterAnswer) => {
    const pending = inFlight;
    inFlight = null;

    // An answer counts only for the request in flight and the latest inputs. One for an older zoom than the map's
    // still pairs with the data, so it draws and the request for this zoom follows.
    if (pending && answer.zoom === pending.zoom && answer.version === latest.inputVersion) {
      readyAnswer = answerBySlot(answer, pending);
    }

    commit();
    requestIfOwed();
  };

  const worker = options.createClusterWorker({
    onAnswer,
    onDown: () => {
      inFlight = null;
      readyAnswer = null;
      workerUp = false;
      // No frame keeps clusters for data they were not computed from. While the worker is down every marker
      // stands alone, and staged rows draw at once.
      commit();
    },
    onUp: () => {
      workerUp = true;
      requestIfOwed();
    },
  });

  const applySlice = ({ delta, last }: Slice, seq: DeltaSeq) => {
    const detectionsBefore = latest.view.detectionsVisible;
    table.apply(delta);

    if (latest.view.detectionsVisible !== detectionsBefore) table.markContextChanged();

    if (!last) return;

    // a chunk before the last one of a build is acked at once and never drawn
    if (table.chunkPending()) {
      ack(seq);

      return;
    }

    pendingSeq = seq;
    commit();
    requestIfOwed();
  };

  // A delta pushed while another is still being applied, from an ack or a lost-ack timeout, waits its turn.
  const queued: (Slice & { seq: DeltaSeq })[] = [];
  let applying = false;
  let sliceTimer: ReturnType<typeof setTimeout> | null = null;

  const applyQueued = () => {
    sliceTimer = null;

    for (let slice = queued.shift(); slice; slice = queued.shift()) {
      applySlice(slice, slice.seq);

      if (!slice.last) {
        sliceTimer = setTimeout(applyQueued, 0);

        return;
      }
    }

    applying = false;
  };

  return {
    applyDelta: (json, seq) => {
      let delta: MapDelta;

      try {
        delta = parseMapDelta(json);
      } catch (error) {
        console.error("[map] dropped delta", seq, error);
        options.onDeltaFailed(seq);

        return;
      }

      for (const slice of slicesOf(delta)) queued.push({ ...slice, seq });

      if (applying) return;

      applying = true;
      applyQueued();
    },
    setMarkerUi: (ui) => {
      const before = latestContext();
      markerUi = ui;

      if (sameContext(before, latestContext())) return;

      table.markContextChanged();
      commit();
      requestIfOwed();
    },
    setIntegerZoom: (zoom) => {
      if (zoom === integerZoom) return;

      integerZoom = zoom;
      // the old zoom's answer stays drawn until the new one is computed, unless clusters stop applying
      commit();
      requestIfOwed();
    },
    redraw: () => {
      if (options.renderer.redraw(drawnState())) options.renderer.publish();
    },
    onAfterRender: () => {
      if (ackOnNextDraw !== null) ack(ackOnNextDraw);
    },
    drawn: drawnState,
    dispose: () => {
      if (sliceTimer) clearTimeout(sliceTimer);

      worker.dispose();
    },
  };
}
