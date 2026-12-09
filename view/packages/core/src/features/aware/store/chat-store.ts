import { EntityComponent } from "@projectqai/proto/components";
import type { Entity } from "@projectqai/proto/world";
import { EntityChange } from "@projectqai/proto/world";
import { create } from "zustand";

import { ensureLocalNode } from "../../../lib/api/use-chat";
import { worldClient } from "../../../lib/api/world-client";
import { createBackoff } from "../../../lib/backoff";
import { startStreamDeadline } from "../../../lib/stream-deadline";
import type { ChatMessage } from "./process-chat";
import { entityToChatMessage } from "./process-chat";

export type { ChatMessage } from "./process-chat";

const CHAT_STREAM_FILTER = {
  or: [{ component: [EntityComponent.EntityComponentChat] }],
};

const BATCH_INTERVAL_MS = 250;

type InputSlot = { pageX: number; pageY: number; width: number; height: number } | null;

type ChatState = {
  messages: Map<string, ChatMessage>;
  sortedMessages: ChatMessage[];
  unreadCount: number;
  lastSeenTimestamp: number;
  replyTo: ChatMessage | null;
  inputSlot: InputSlot;
};

type ChatActions = {
  startStream: () => void;
  stopStream: () => void;
  /** Keeps the stream open for a chat pane. The returned release closes it after the last pane. */
  holdStream: () => () => void;
  markRead: () => void;
  reset: () => void;
  setReplyTo: (msg: ChatMessage | null) => void;
  setInputSlot: (slot: InputSlot) => void;
  registerPinToBottom: (fn: (() => void) | null) => void;
  pinToBottom: () => void;
};

let pinToBottomFn: (() => void) | null = null;
let abortController: AbortController | null = null;
let reconnectTimeout: ReturnType<typeof setTimeout> | null = null;
let flushTimeout: ReturnType<typeof setTimeout> | null = null;

// The app allows the stream while it is shown. Only a mounted chat pane reads the messages, so the
// stream is open only while one holds it.
let streamAllowed = false;
let holders = 0;

function closeStream() {
  abortController?.abort();
  abortController = null;

  if (reconnectTimeout) {
    clearTimeout(reconnectTimeout);
    reconnectTimeout = null;
  }

  if (flushTimeout) {
    clearTimeout(flushTimeout);
    flushTimeout = null;
  }
}

function sortByTimestamp(a: ChatMessage, b: ChatMessage): number {
  return a.timestamp - b.timestamp;
}

function deriveState(messages: Map<string, ChatMessage>) {
  const sorted: ChatMessage[] = [];

  for (const msg of messages.values()) {
    if (!msg.isReaction) sorted.push(msg);
  }

  sorted.sort(sortByTimestamp);
  return { sortedMessages: sorted };
}

export const useChatStore = create<ChatState & ChatActions>()((set, get) => ({
  messages: new Map(),
  sortedMessages: [],
  unreadCount: 0,
  lastSeenTimestamp: 0,
  replyTo: null,
  inputSlot: null,

  setReplyTo: (msg) => set({ replyTo: msg }),
  setInputSlot: (slot) => set({ inputSlot: slot }),

  registerPinToBottom: (fn) => {
    pinToBottomFn = fn;
  },

  pinToBottom: () => {
    pinToBottomFn?.();
  },

  startStream: () => {
    streamAllowed = true;

    if (abortController || holders === 0) return;

    abortController = new AbortController();
    const controller = abortController;

    const backoff = createBackoff(250, 5000);
    const pendingUpdates = new Map<string, Entity>();
    let flushScheduled = false;

    const flushUpdates = () => {
      flushScheduled = false;
      if (pendingUpdates.size === 0) return;

      const batch = new Map(pendingUpdates);
      pendingUpdates.clear();

      set((state) => {
        const messages = new Map(state.messages);
        let newCount = 0;
        for (const [id, entity] of batch) {
          const msg = entityToChatMessage(entity);
          if (!msg) continue;
          if (!messages.has(id) && !msg.isReaction && msg.timestamp > state.lastSeenTimestamp) {
            newCount++;
          }
          messages.set(id, msg);
        }

        return {
          messages,
          ...deriveState(messages),
          unreadCount: state.unreadCount + newCount,
        };
      });
    };

    const scheduleFlush = () => {
      if (flushScheduled) return;
      flushScheduled = true;
      flushTimeout = setTimeout(flushUpdates, BATCH_INTERVAL_MS);
    };

    function handleStreamError() {
      const signal = controller.signal;

      if (signal.aborted) return;

      const delay = backoff.next();
      reconnectTimeout = setTimeout(() => {
        if (signal.aborted) return;

        pendingUpdates.clear();
        if (flushTimeout) {
          clearTimeout(flushTimeout);
          flushTimeout = null;
        }
        flushScheduled = false;

        void stream();
      }, delay);
    }

    async function stream() {
      const signal = controller.signal;

      if (signal.aborted) return;

      const deadline = startStreamDeadline(signal);

      try {
        await ensureLocalNode();

        if (signal.aborted) return;

        let opened = false;

        for await (const event of worldClient.watchEntities(
          { filter: CHAT_STREAM_FILTER, behaviour: { maxRateHz: 10000 } },
          { signal: deadline.signal },
        )) {
          if (signal.aborted) break;

          deadline.heard();

          if (!opened) {
            opened = true;
            backoff.reset();
          }

          const { entity, t } = event;
          if (!entity?.id) continue;

          if (t === EntityChange.EntityChangeUpdated || t === EntityChange.EntityChangeReplaced) {
            pendingUpdates.set(entity.id, entity);
            scheduleFlush();
          }
        }

        handleStreamError();
      } catch {
        handleStreamError();
      } finally {
        deadline.stop();
      }
    }

    void stream();
  },

  stopStream: () => {
    streamAllowed = false;
    closeStream();
  },

  holdStream: () => {
    holders++;

    if (streamAllowed) get().startStream();

    let released = false;

    return () => {
      if (released) return;

      released = true;
      holders--;

      if (holders === 0) closeStream();
    };
  },

  markRead: () => {
    set({ unreadCount: 0, lastSeenTimestamp: Date.now() });
  },

  reset: () => {
    streamAllowed = false;
    closeStream();
    set({
      messages: new Map(),
      sortedMessages: [],
      unreadCount: 0,
      lastSeenTimestamp: 0,
    });
  },
}));
