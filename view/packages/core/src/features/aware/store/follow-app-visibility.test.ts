import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

type OpenedStream = {
  stream: "entities" | "chat";
  signal: AbortSignal;
  send: (event: { t: number }) => void;
  fail: (err: Error) => void;
};

const { appState, opened } = vi.hoisted(() => {
  const listeners = new Set<(state: string) => void>();
  const opened: OpenedStream[] = [];

  return {
    appState: {
      current: "active",
      listeners,
      set(next: string) {
        this.current = next;

        for (const listener of listeners) listener(next);
      },
    },
    opened,
  };
});

vi.mock("react-native", () => ({
  Platform: { OS: "android" },
  AppState: {
    get currentState() {
      return appState.current;
    },
    addEventListener: (_type: string, listener: (state: string) => void) => {
      appState.listeners.add(listener);

      return { remove: () => appState.listeners.delete(listener) };
    },
  },
}));

vi.mock("../../../lib/api/use-chat", () => ({ ensureLocalNode: async () => ({}) }));

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn() } }));

vi.mock("../../../lib/api/world-client", () => ({
  worldClient: {
    getLocalNode: () => new Promise(() => {}),
    listEntities: async () => ({ entities: [] }),
    watchEntities: (request: { filter: unknown }, { signal }: { signal: AbortSignal }) => {
      const stream: OpenedStream = {
        stream: request.filter === ENTITY_STREAM_FILTER ? "entities" : "chat",
        signal,
        send: () => {},
        fail: () => {},
      };

      opened.push(stream);

      const next = () =>
        new Promise((resolve, reject) => {
          stream.send = (event) => resolve({ value: event, done: false });
          stream.fail = reject;
          signal.addEventListener("abort", () => reject(new Error("aborted")));
        });

      return { [Symbol.asyncIterator]: () => ({ next }) };
    },
  },
}));

import { EntityChange } from "@projectqai/proto/world";

import { useChatStore } from "./chat-store";
import { ENTITY_STREAM_FILTER } from "./entity-filters";
import { selectIsConnected, selectStreamError, useEntityStore } from "./entity-store";
import { followAppVisibility } from "./follow-app-visibility";

const media = { suspend: vi.fn(), resume: vi.fn() };

// what the aware screen does on mount and unmount, with a chat pane in its layout unless told not
function mount({ chatPane = true } = {}) {
  useEntityStore.getState().startStream();
  useChatStore.getState().startStream();
  const release = followAppVisibility(() => media);
  const releasePane = chatPane ? useChatStore.getState().holdStream() : () => {};

  return () => {
    releasePane();
    release();
    useEntityStore.getState().stopStream();
    useChatStore.getState().stopStream();
  };
}

const hide = () => appState.set("background");
const show = () => appState.set("active");
const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);

const count = (onlyOpen: boolean) => ({
  entities: opened.filter((o) => o.stream === "entities" && (!onlyOpen || !o.signal.aborted))
    .length,
  chat: opened.filter((o) => o.stream === "chat" && (!onlyOpen || !o.signal.aborted)).length,
});

const live = () => count(true);
const total = () => count(false);

let unmount: () => void = () => {};

beforeEach(async () => {
  vi.useFakeTimers();
  opened.length = 0;
  media.suspend.mockClear();
  media.resume.mockClear();
  appState.current = "active";
  unmount = mount();
  await wait(0);
});

afterEach(() => {
  unmount();
  appState.listeners.clear();
  useEntityStore.getState().reset();
  useChatStore.getState().reset();
  vi.useRealTimers();
});

describe("followAppVisibility on Android", () => {
  it("closes both streams once the Android app has been hidden for more than 10 s", async () => {
    expect(live()).toEqual({ entities: 1, chat: 1 });

    hide();
    await wait(5_000);
    expect(live()).toEqual({ entities: 1, chat: 1 });

    await wait(6_000);
    expect(live()).toEqual({ entities: 0, chat: 0 });
  });

  it("suspends the videos with the streams and resumes them on return", async () => {
    hide();
    await wait(5_000);
    expect(media.suspend).not.toHaveBeenCalled();

    await wait(6_000);
    expect(media.suspend).toHaveBeenCalledTimes(1);
    expect(media.resume).not.toHaveBeenCalled();

    show();
    expect(media.resume).toHaveBeenCalledTimes(1);
  });

  it("resumes the videos when the screen unmounts while they are suspended", async () => {
    hide();
    await wait(11_000);
    unmount();

    expect(media.resume).toHaveBeenCalledTimes(1);
  });

  it("reconnects on return when the close timer could not run in the background", async () => {
    hide();
    vi.setSystemTime(Date.now() + 60_000);
    show();
    await wait(20_000);

    expect(total()).toEqual({ entities: 2, chat: 2 });
    expect(live()).toEqual({ entities: 1, chat: 1 });
  });

  it("fast toggles never open a second stream or close a visible one", async () => {
    for (let i = 0; i < 4; i++) {
      hide();
      await wait(6_000);
      show();
      await wait(1_000);
    }

    expect(live()).toEqual({ entities: 1, chat: 1 });

    hide();
    await wait(11_000);

    for (let i = 0; i < 3; i++) {
      show();
      await wait(500);
      hide();
      await wait(500);
    }

    show();
    await wait(20_000);

    expect(total()).toEqual({ entities: 2, chat: 2 });
    expect(live()).toEqual({ entities: 1, chat: 1 });
  });

  it("stays stopped after an unmount while hidden", async () => {
    hide();
    await wait(11_000);
    unmount();
    show();
    await wait(20_000);

    expect(total()).toEqual({ entities: 1, chat: 1 });
    expect(live()).toEqual({ entities: 0, chat: 0 });
  });

  it("closes the streams of a screen that mounts while hidden", async () => {
    unmount();
    appState.current = "background";
    unmount = mount();
    await wait(11_000);

    expect(live()).toEqual({ entities: 0, chat: 0 });
  });

  it("an unmount early in a hidden stretch leaves the next screen's streams alone", async () => {
    hide();
    await wait(2_000);
    unmount();
    unmount = mount();
    await wait(2_000);
    show();
    await wait(20_000);

    expect(live()).toEqual({ entities: 1, chat: 1 });
  });

  it("replaces a stream that was started while closed, since a hidden page may have frozen it", async () => {
    hide();
    await wait(11_000);
    useEntityStore.getState().startStream();
    await wait(1_000);
    show();
    await wait(20_000);

    expect(total()).toEqual({ entities: 3, chat: 2 });
    expect(live()).toEqual({ entities: 1, chat: 1 });
  });
});

describe("an app showing no chat pane", () => {
  it("opens no chat stream, also not when it returns from a hidden stretch", async () => {
    unmount();
    opened.length = 0;
    unmount = mount({ chatPane: false });
    await wait(0);

    expect(live()).toEqual({ entities: 1, chat: 0 });

    hide();
    await wait(11_000);
    show();
    await wait(20_000);

    expect(total()).toEqual({ entities: 2, chat: 0 });
  });
});

describe("connection status across a reopen after a hidden stretch", () => {
  const entityStream = () => opened.filter((o) => o.stream === "entities").at(-1)!;

  it("reads as connecting from the return until the reopened stream sends", async () => {
    entityStream().send({ t: EntityChange.EntityChangeHeartbeat });
    await wait(0);
    expect(selectIsConnected(useEntityStore.getState())).toBe(true);

    hide();
    await wait(11_000);
    show();
    await wait(0);

    expect(total().entities).toBe(2);
    expect(selectIsConnected(useEntityStore.getState()), "nothing has arrived yet").toBe(false);
    expect(selectStreamError(useEntityStore.getState())).toBeNull();

    entityStream().send({ t: EntityChange.EntityChangeHeartbeat });
    await wait(0);

    expect(selectIsConnected(useEntityStore.getState())).toBe(true);
  });

  it("still shows a drop from before the hidden stretch after the return", async () => {
    entityStream().fail(new Error("engine gone"));
    await wait(0);

    hide();
    await wait(11_000);
    show();
    await wait(0);

    expect(selectIsConnected(useEntityStore.getState())).toBe(false);
    expect(selectStreamError(useEntityStore.getState())).toEqual(new Error("engine gone"));
  });
});
