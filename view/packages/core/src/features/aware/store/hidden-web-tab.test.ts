import { create } from "@bufbuild/protobuf";
import { MetricKind, MetricSchema, MetricUnit } from "@projectqai/proto/metrics";
import type { Entity } from "@projectqai/proto/world";
import { EntityChange, EntitySchema } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

type OpenedStream = {
  stream: "entities" | "chat";
  signal: AbortSignal;
  send: (event: { entity: Entity; t: EntityChange }) => void;
};

// A browser page: frames run only while it is visible, and the app state follows its visibility.
const { page, opened } = vi.hoisted(() => {
  const listeners = new Map<string, Set<() => void>>();
  const frames = new Map<number, (time: number) => void>();
  let lastFrame = 0;
  let visibility: "visible" | "hidden" = "visible";

  const dispatch = (type: string) => {
    for (const listener of listeners.get(type) ?? []) listener();
  };

  const page = {
    get visibilityState() {
      return visibility;
    },
    addEventListener: (type: string, listener: () => void) => {
      if (!listeners.has(type)) listeners.set(type, new Set());

      listeners.get(type)!.add(listener);
    },
    removeEventListener: (type: string, listener: () => void) =>
      listeners.get(type)?.delete(listener),
    setVisibility(state: "visible" | "hidden") {
      visibility = state;
      dispatch("visibilitychange");
    },
    // a frozen page runs no timers, so only the wall clock moves until the browser resumes it
    freezeAndResume(frozenMs: number) {
      vi.setSystemTime(Date.now() + frozenMs);
      dispatch("resume");
    },
    paint() {
      if (visibility === "hidden") return;

      const due = [...frames.values()];
      frames.clear();

      for (const callback of due) callback(performance.now());
    },
  };

  vi.stubGlobal("document", page);
  globalThis.requestAnimationFrame = (callback) => {
    frames.set(++lastFrame, callback);

    return lastFrame;
  };

  globalThis.cancelAnimationFrame = (handle) => {
    if (handle != null) frames.delete(handle);
  };

  const opened: OpenedStream[] = [];

  return { page, opened };
});

vi.mock("react-native", () => ({
  Platform: { OS: "web" },
  AppState: {
    get currentState() {
      return page.visibilityState === "hidden" ? "background" : "active";
    },
    addEventListener: (_type: string, listener: (state: string) => void) => {
      const onChange = () => listener(page.visibilityState === "hidden" ? "background" : "active");
      page.addEventListener("visibilitychange", onChange);

      return { remove: () => page.removeEventListener("visibilitychange", onChange) };
    },
  },
}));

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn() } }));

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: {
    getLocalNode: async () => ({ nodeId: "node-7" }),
    listEntities: async () => ({ entities: [] }),
    watchEntities: (request: { filter: unknown }, { signal }: { signal: AbortSignal }) => {
      const stream: OpenedStream = {
        stream: request.filter === ENTITY_STREAM_FILTER ? "entities" : "chat",
        signal,
        send: () => {},
      };

      opened.push(stream);

      const next = () =>
        new Promise((resolve, reject) => {
          stream.send = (event) => resolve({ value: event, done: false });
          signal.addEventListener("abort", () => reject(new Error("aborted")));
        });

      return { [Symbol.asyncIterator]: () => ({ next }) };
    },
  },
}));

import { useAlarmStore } from "../../sensors/alarm-store";
import { registerMonitoredEntity, watchAlarms } from "../../sensors/use-alarm-effects";
import { useChatStore } from "./chat-store";
import { ENTITY_STREAM_FILTER } from "./entity-filters";
import { getLiveEntity, useEntityStore } from "./entity-store";
import { followAppVisibility } from "./follow-app-visibility";

function radiationSensor(id: string, hazardFlag: number, doseRate: number): Entity {
  return create(EntitySchema, {
    id,
    label: `Sensor ${id}`,
    device: {},
    link: {},
    metric: {
      metrics: [
        create(MetricSchema, {
          id: 1,
          kind: MetricKind.MetricKindRadiationHazard,
          unit: MetricUnit.MetricUnitMicrosievertPerHour,
          val: { case: "double", value: doseRate },
        }),
        create(MetricSchema, {
          id: 99,
          kind: MetricKind.MetricKindCount,
          unit: MetricUnit.MetricUnitBin,
          val: { case: "double", value: hazardFlag },
        }),
      ],
    },
  });
}

const media = { suspend: vi.fn(), resume: vi.fn() };
const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);
const entityStreams = () => opened.filter((o) => o.stream === "entities");
const openStreams = () => opened.filter((o) => !o.signal.aborted).map((o) => o.stream);

async function send(entity: Entity) {
  entityStreams().at(-1)!.send({ entity, t: EntityChange.EntityChangeReplaced });
  await wait(0);
}

const doseRate = (id: string) => {
  const metric = getLiveEntity(id)?.metric?.metrics.find((m) => m.id === 1);

  return metric?.val.case === "double" ? metric.val.value : undefined;
};

const raised = () => [...useAlarmStore.getState().activeAlarms.keys()];

let unmount: () => void = () => {};

beforeEach(async () => {
  vi.useFakeTimers({
    toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval", "Date", "performance"],
  });
  opened.length = 0;
  page.setVisibility("visible");
  useAlarmStore.setState({ activeAlarms: new Map() });

  const display = setInterval(page.paint, 16);

  // what the aware screen does on mount and unmount, with a chat pane in its layout
  useEntityStore.getState().startStream();
  useChatStore.getState().startStream();
  const release = followAppVisibility(() => media);
  const releasePane = useChatStore.getState().holdStream();

  unmount = () => {
    releasePane();
    release();
    clearInterval(display);
  };

  await wait(0);
});

afterEach(() => {
  unmount();
  useEntityStore.getState().reset();
  useChatStore.getState().reset();
  vi.useRealTimers();
});

describe("a hidden web tab", () => {
  it("applies live changes while hidden", async () => {
    await send(radiationSensor("rad-north-2", 0, 0.18));
    await wait(16);
    page.setVisibility("hidden");
    await wait(3_000);

    await send(radiationSensor("rad-north-2", 0, 0.43));
    await wait(1_000);

    expect(doseRate("rad-north-2")).toBe(0.43);
  });

  it("applies a change that was waiting for a frame when the tab was hidden", async () => {
    await send(radiationSensor("rad-south-5", 0, 0.21));
    page.setVisibility("hidden");
    await wait(1_000);

    expect(doseRate("rad-south-5")).toBe(0.21);
  });

  it("keeps its streams open and raises a hardware alarm a minute after it was hidden", async () => {
    await send(radiationSensor("rad-east-4", 0, 0.31));
    await wait(16);
    onTestFinished(watchAlarms(useAlarmStore.getState().trigger));
    onTestFinished(registerMonitoredEntity("rad-east-4"));

    page.setVisibility("hidden");
    await wait(60_000);

    expect(openStreams()).toEqual(["entities", "chat"]);
    expect(media.suspend, "the videos keep playing").not.toHaveBeenCalled();

    await send(radiationSensor("rad-east-4", 1, 7.8));
    await wait(1_000);

    expect(raised()).toEqual(["rad-east-4"]);

    page.setVisibility("visible");
    await wait(20_000);

    expect(opened.length, "no reconnect on return").toBe(2);
  });

  it("reconnects both streams as soon as a frozen page resumes", async () => {
    page.setVisibility("hidden");
    await wait(40_000);
    page.freezeAndResume(7 * 60_000);
    await wait(1_000);

    expect(opened.map((o) => [o.stream, o.signal.aborted])).toEqual([
      ["entities", true],
      ["chat", true],
      ["entities", false],
      ["chat", false],
    ]);

    page.setVisibility("visible");
    await wait(20_000);

    expect(opened.length, "no second reconnect on return").toBe(4);
  });
});
