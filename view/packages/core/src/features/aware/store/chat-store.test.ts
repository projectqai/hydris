import { create } from "@bufbuild/protobuf";
import type { Entity, ListEntitiesRequest } from "@projectqai/proto/world";
import { EntityChange, EntitySchema } from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

type StreamEvent = { entity?: Entity; t: EntityChange };

type Engine = {
  world: Map<string, Entity>;
  push: ((event: StreamEvent) => void) | null;
  fail: (() => void) | null;
  end: (() => void) | null;
  refusing: boolean;
  watchedAt: number[];
};

const engine = vi.hoisted(
  (): Engine => ({
    world: new Map(),
    push: null,
    fail: null,
    end: null,
    refusing: false,
    watchedAt: [],
  }),
);

function refusedStream(): AsyncIterableIterator<StreamEvent> {
  return {
    [Symbol.asyncIterator]() {
      return this;
    },
    next: () => Promise.reject(new Error("watch refused")),
  };
}

function openStream(signal: AbortSignal) {
  const queue: StreamEvent[] = [];

  let waiting: {
    resolve: (r: IteratorResult<StreamEvent>) => void;
    reject: (e: Error) => void;
  } | null = null;

  let failure: Error | null = null;
  let ended = false;

  const fail = (error: Error) => {
    failure = error;
    waiting?.reject(error);
    waiting = null;
  };

  signal.addEventListener("abort", () => fail(new Error("aborted")));
  engine.fail = () => fail(new Error("stream lost"));
  engine.end = () => {
    ended = true;
    waiting?.resolve({ value: undefined, done: true });
    waiting = null;
  };

  engine.push = (event) => {
    if (failure || ended) return;

    if (!waiting) {
      queue.push(event);

      return;
    }

    waiting.resolve({ value: event, done: false });
    waiting = null;
  };

  engine.push({ t: EntityChange.EntityChangeInvalid });

  for (const entity of engine.world.values()) {
    engine.push({ entity, t: EntityChange.EntityChangeUpdated });
  }

  engine.push({ t: EntityChange.EntityChangeHeartbeat });

  const iterator: AsyncIterableIterator<StreamEvent> = {
    [Symbol.asyncIterator]() {
      return this;
    },
    next() {
      const event = queue.shift();

      if (event) return Promise.resolve({ value: event, done: false });

      if (failure) return Promise.reject(failure);

      if (ended) return Promise.resolve({ value: undefined, done: true });

      return new Promise((resolve, reject) => {
        waiting = { resolve, reject };
      });
    },
  };

  return iterator;
}

vi.mock("../../../lib/api/use-chat", () => ({ ensureLocalNode: async () => ({}) }));

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: {
    watchEntities: (_request: ListEntitiesRequest, { signal }: { signal: AbortSignal }) => {
      engine.watchedAt.push(Date.now());

      return engine.refusing ? refusedStream() : openStream(signal);
    },
  },
}));

import { useChatStore } from "./chat-store";

function message(id: string, text: string, second: number): Entity {
  return create(EntitySchema, {
    id,
    label: "Base",
    chat: { sender: "base", message: text },
    lifetime: { from: { seconds: 1_700_000_000n + BigInt(second), nanos: 0 } },
  });
}

function send(entity: Entity) {
  engine.world.set(entity.id, entity);
  engine.push?.({ entity, t: EntityChange.EntityChangeUpdated });
}

const texts = () => useChatStore.getState().sortedMessages.map((m) => m.text);

// a chat pane is shown unless a test releases it
let releasePane = () => {};

beforeEach(() => {
  vi.useFakeTimers();
  engine.world.clear();
  engine.refusing = false;
  engine.watchedAt = [];
  useChatStore.getState().reset();
  releasePane = useChatStore.getState().holdStream();
});

afterEach(() => {
  releasePane();
  useChatStore.getState().reset();
  vi.useRealTimers();
});

describe("chat panes", () => {
  it("keeps the stream while any chat pane is shown and closes it after the last", async () => {
    releasePane();
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(0);

    expect(engine.watchedAt).toHaveLength(0);

    const first = useChatStore.getState().holdStream();
    const second = useChatStore.getState().holdStream();
    await vi.advanceTimersByTimeAsync(0);
    first();
    first();
    send(message("m1", "alpha", 1));
    await vi.advanceTimersByTimeAsync(250);

    expect(engine.watchedAt).toHaveLength(1);
    expect(texts()).toEqual(["alpha"]);

    second();
    send(message("m2", "bravo", 2));
    await vi.advanceTimersByTimeAsync(250);

    expect(texts()).toEqual(["alpha"]);
  });
});

describe("chat across reconnects", () => {
  it("keeps every message and picks up the ones sent while disconnected", async () => {
    send(message("m1", "alpha", 1));
    send(message("m2", "bravo", 2));
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(0);
    send(message("m3", "charlie", 3));
    await vi.advanceTimersByTimeAsync(250);

    expect(texts()).toEqual(["alpha", "bravo", "charlie"]);

    const lost: string[] = [];

    const unsubscribe = useChatStore.subscribe((state, prev) => {
      for (const id of prev.messages.keys()) {
        if (!state.messages.has(id)) lost.push(id);
      }
    });

    engine.fail?.();
    engine.world.delete("m1");
    send(message("m4", "delta", 4));
    await vi.advanceTimersByTimeAsync(500);

    expect(texts()).toEqual(["alpha", "bravo", "charlie", "delta"]);

    useChatStore.getState().stopStream();
    send(message("m5", "echo", 5));
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(250);
    unsubscribe();

    expect(texts()).toEqual(["alpha", "bravo", "charlie", "delta", "echo"]);
    expect(lost).toEqual([]);
  });

  it("shows a message the engine sends as a whole replacement", async () => {
    send(message("m1", "alpha", 1));
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(0);
    engine.push?.({ entity: message("m2", "bravo", 2), t: EntityChange.EntityChangeReplaced });
    await vi.advanceTimersByTimeAsync(250);

    expect(texts()).toEqual(["alpha", "bravo"]);
  });

  it("reconnects when the engine ends the stream", async () => {
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(0);

    engine.end?.();
    send(message("m1", "alpha", 1));
    await vi.advanceTimersByTimeAsync(500);

    expect(texts()).toEqual(["alpha"]);
  });
});

describe("a watch the engine keeps refusing", () => {
  it("retries less and less often", async () => {
    engine.refusing = true;
    const start = Date.now();
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(1_750);

    expect(engine.watchedAt.map((at) => at - start)).toEqual([0, 250, 750, 1_750]);
  });

  it("starts over at the shortest wait once a watch opens", async () => {
    engine.refusing = true;
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(1_000);
    engine.refusing = false;
    await vi.advanceTimersByTimeAsync(1_000);
    engine.fail?.();
    const before = engine.watchedAt.length;
    await vi.advanceTimersByTimeAsync(250);

    expect(engine.watchedAt.length).toBe(before + 1);
  });
});

describe("a silent chat stream", () => {
  it("waits another 90 s after a heartbeat", async () => {
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(89_000);
    engine.push?.({ t: EntityChange.EntityChangeHeartbeat });
    engine.world.set("m1", message("m1", "alpha", 1));
    await vi.advanceTimersByTimeAsync(89_999);

    expect(texts()).toEqual([]);

    await vi.advanceTimersByTimeAsync(501);

    expect(texts()).toEqual(["alpha"]);
  });

  it("leaves no timer behind from a stream that dropped", async () => {
    useChatStore.getState().startStream();
    await vi.advanceTimersByTimeAsync(1_000);
    const timersWithOneStream = vi.getTimerCount();

    engine.fail?.();
    await vi.advanceTimersByTimeAsync(1_250);

    expect(vi.getTimerCount()).toBe(timersWithOneStream);
  });
});
