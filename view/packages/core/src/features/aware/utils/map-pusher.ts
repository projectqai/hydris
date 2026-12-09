import type { WireDelta } from "@hydris/map-engine/engine/map-delta";

// Silence counts as drawn, so a lost confirmation cannot freeze the map. Each silence in a row
// doubles the wait, so a slow device is not flooded.
const DRAWN_TIMEOUT_MS = 1000;
const MAX_DRAWN_TIMEOUT_MS = 8000;

export type MapPusher = {
  changed: () => void;
  drawn: (seq: number) => void;
  stop: () => void;
};

type MapPusherOptions = {
  send: (delta: WireDelta, seq: number) => void;
  build: () => Iterator<WireDelta>;
};

function isEmpty(delta: WireDelta): boolean {
  return (
    delta.entities.length === 0 && delta.removed.length === 0 && !delta.fullRebuild && !delta.view
  );
}

export function createMapPusher({ send, build }: MapPusherOptions): MapPusher {
  let inFlight: number | null = null;
  let chunks: Iterator<WireDelta> | null = null;
  let nextSeq = 1;
  let dirty = false;
  let stopped = false;
  let drawnTimeoutMs = DRAWN_TIMEOUT_MS;
  let timer: ReturnType<typeof setTimeout> | null = null;

  // armed before sending, so a send that throws counts as a map that stayed silent
  const deliver = (delta: WireDelta, seq: number) => {
    inFlight = seq;

    if (timer) clearTimeout(timer);

    timer = setTimeout(() => {
      drawnTimeoutMs = Math.min(drawnTimeoutMs * 2, MAX_DRAWN_TIMEOUT_MS);
      advance();
    }, drawnTimeoutMs);
    send(delta, seq);
  };

  function advance() {
    inFlight = null;

    while (!stopped) {
      const step = chunks?.next();

      if (step && !step.done) {
        if (isEmpty(step.value)) continue;

        deliver(step.value, nextSeq++);

        return;
      }

      if (!dirty) {
        chunks = null;

        return;
      }

      dirty = false;
      chunks = build();
    }
  }

  return {
    changed: () => {
      dirty = true;

      if (inFlight === null) advance();
    },
    drawn: (seq) => {
      if (seq !== inFlight) return;

      if (timer) clearTimeout(timer);

      drawnTimeoutMs = DRAWN_TIMEOUT_MS;
      advance();
    },
    stop: () => {
      stopped = true;

      if (timer) clearTimeout(timer);
    },
  };
}
