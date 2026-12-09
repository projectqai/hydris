import { create } from "@bufbuild/protobuf";
import { MetricKind, MetricSchema, MetricUnit } from "@projectqai/proto/metrics";
import type { Entity } from "@projectqai/proto/world";
import { EntityChange, EntitySchema } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";

vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);
});

const watchEntitiesMock = vi.fn();

vi.mock("../../lib/api/world-client", () => ({
  worldClient: {
    watchEntities: (...args: Parameters<typeof watchEntitiesMock>) => watchEntitiesMock(...args),
    getLocalNode: () => new Promise(() => {}),
  },
}));

import { useEntityStore } from "../aware/store/entity-store";
import { diffHistory } from "../aware/utils/history-frame";
import { useAlarmStore } from "./alarm-store";
import { registerMonitoredEntity, watchAlarms } from "./use-alarm-effects";

type StreamEvent = { entity: Entity; t: EntityChange };

async function startLiveStream() {
  const queue: StreamEvent[] = [];
  let waiting: ((r: IteratorResult<StreamEvent>) => void) | null = null;

  watchEntitiesMock.mockReturnValue({
    [Symbol.asyncIterator]() {
      return this;
    },
    next: () => {
      const item = queue.shift();

      if (item) return Promise.resolve({ value: item, done: false });

      return new Promise((resolve) => (waiting = resolve));
    },
  });
  useEntityStore.getState().startStream();
  await vi.advanceTimersByTimeAsync(0);

  return async (entity: Entity) => {
    const event = { entity, t: EntityChange.EntityChangeReplaced };

    if (waiting) waiting({ value: event, done: false });
    else queue.push(event);

    waiting = null;
    await vi.advanceTimersByTimeAsync(16);
  };
}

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

const raised = () => [...useAlarmStore.getState().activeAlarms.keys()];

async function showRecorded(recorded: Entity[], at: number) {
  const { entities, applyHistory } = useEntityStore.getState();
  applyHistory(diffHistory(entities, recorded, at));
  await vi.advanceTimersByTimeAsync(16);
}

const REWOUND_TO = Date.UTC(2026, 10, 16, 7, 42);

beforeEach(() => {
  vi.useFakeTimers();
  useEntityStore.getState().reset();
  useAlarmStore.setState({ activeAlarms: new Map() });
});

afterEach(() => {
  useEntityStore.getState().reset();
  vi.useRealTimers();
});

function showWidget(sensorId: string) {
  const hide = registerMonitoredEntity(sensorId);
  onTestFinished(hide);

  return hide;
}

function watch(sensorId: string) {
  onTestFinished(watchAlarms(useAlarmStore.getState().trigger));

  return showWidget(sensorId);
}

async function raiseAndAcknowledge(push: (entity: Entity) => Promise<void>, sensorId: string) {
  await push(radiationSensor(sensorId, 1, 5.3));
  expect(raised(), "first alarm").toEqual([sensorId]);
  useAlarmStore.getState().acknowledge(sensorId);
}

async function reconnect() {
  const { stopStream, startStream } = useEntityStore.getState();
  stopStream();
  startStream();
  await vi.advanceTimersByTimeAsync(0);
}

describe("hardware alarms while history is shown", () => {
  it("raises a live alarm that rises while the map shows a recorded instant", async () => {
    const push = await startLiveStream();
    await push(radiationSensor("rad-east-4", 0, 0.31));
    watch("rad-east-4");

    await showRecorded([radiationSensor("rad-east-4", 0, 0.12)], REWOUND_TO);
    await push(radiationSensor("rad-east-4", 1, 7.8));

    expect(raised(), "live alarm while rewound").toEqual(["rad-east-4"]);
    expect(useAlarmStore.getState().activeAlarms.get("rad-east-4")?.reading).toMatchObject({
      primary: { value: 7.8 },
    });
  });

  it("raises nothing for a recorded instant in which the sensor was alarming", async () => {
    const push = await startLiveStream();
    await push(radiationSensor("rad-west-7", 0, 0.27));
    watch("rad-west-7");

    await showRecorded([radiationSensor("rad-west-7", 1, 9.4)], REWOUND_TO);
    await push(radiationSensor("rad-west-7", 0, 0.29));
    onTestFinished(registerMonitoredEntity("rad-west-7"));
    await showRecorded([radiationSensor("rad-west-7", 1, 8.6)], REWOUND_TO - 60_000);
    useEntityStore.getState().resumeLive();

    expect(raised(), "recorded alarm").toEqual([]);
  });
});

describe("hardware alarms across a hidden widget", () => {
  it("stays quiet after an acknowledge while the flag stays up", async () => {
    const push = await startLiveStream();
    await push(radiationSensor("rad-north-3", 0, 0.24));
    const hide = watch("rad-north-3");
    await raiseAndAcknowledge(push, "rad-north-3");

    await push(radiationSensor("rad-north-3", 1, 6.4));
    expect(raised(), "flag still up").toEqual([]);

    hide();
    await push(radiationSensor("rad-north-3", 1, 6.9));
    showWidget("rad-north-3");
    await push(radiationSensor("rad-north-3", 1, 7.2));
    expect(raised(), "widget back, flag never dropped").toEqual([]);

    await reconnect();
    await push(radiationSensor("rad-north-3", 1, 7.5));
    expect(raised(), "entities cleared and refilled").toEqual([]);
  });

  it("stays quiet when the flag rose and cleared while the widget was hidden", async () => {
    const push = await startLiveStream();
    await push(radiationSensor("rad-south-8", 0, 0.19));
    const hide = watch("rad-south-8");
    await raiseAndAcknowledge(push, "rad-south-8");

    hide();
    await push(radiationSensor("rad-south-8", 0, 0.22));
    await push(radiationSensor("rad-south-8", 1, 5.8));
    await push(radiationSensor("rad-south-8", 0, 0.26));
    showWidget("rad-south-8");
    await push(radiationSensor("rad-south-8", 0, 0.21));

    expect(raised()).toEqual([]);
  });

  it("raises a flag that is already up when its widget first shows", async () => {
    const push = await startLiveStream();
    onTestFinished(watchAlarms(useAlarmStore.getState().trigger));
    await push(radiationSensor("rad-west-2", 1, 8.3));
    expect(raised(), "no widget yet").toEqual([]);

    showWidget("rad-west-2");

    expect(raised()).toEqual(["rad-west-2"]);
  });

  it("raises a flag that rose while the widget was hidden when it shows again", async () => {
    const push = await startLiveStream();
    await push(radiationSensor("rad-east-9", 0, 0.17));
    const hide = watch("rad-east-9");
    await raiseAndAcknowledge(push, "rad-east-9");

    hide();
    await push(radiationSensor("rad-east-9", 0, 0.2));
    await push(radiationSensor("rad-east-9", 1, 9.1));
    expect(raised(), "widget hidden").toEqual([]);

    showWidget("rad-east-9");

    expect(raised()).toEqual(["rad-east-9"]);
  });
});
