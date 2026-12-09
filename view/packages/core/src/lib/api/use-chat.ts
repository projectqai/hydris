import { create } from "@bufbuild/protobuf";
import { timestampNow } from "@bufbuild/protobuf/wkt";
import { ChatComponentSchema, EntitySchema, LifetimeSchema } from "@projectqai/proto/world";
import { useState } from "react";

import { worldClient } from "./world-client";

let cachedNodeId: string | null = null;
let cachedSelfEntityId: string | null = null;
let cachedSelfLabel: string | null = null;
let inflightRequest: Promise<{ nodeId: string; entityId: string }> | null = null;
let lastNanos = 0n;

function nextId(nodeId: string): string {
  let nanos = BigInt(Date.now()) * 1_000_000n;
  if (nanos <= lastNanos) nanos = lastNanos + 1n;
  lastNanos = nanos;
  return `hydris.chat.${nodeId}.${nanos}`;
}

export async function ensureLocalNode() {
  if (cachedNodeId && cachedSelfEntityId) {
    return { nodeId: cachedNodeId, entityId: cachedSelfEntityId };
  }

  if (inflightRequest) return inflightRequest;

  inflightRequest = worldClient
    .getLocalNode({})
    .then((response) => {
      cachedNodeId = response.nodeId;
      cachedSelfEntityId = response.entity?.id ?? response.nodeId;
      cachedSelfLabel = response.entity?.label ?? null;
      inflightRequest = null;
      return { nodeId: cachedNodeId, entityId: cachedSelfEntityId };
    })
    .catch((err) => {
      inflightRequest = null;
      throw err;
    });

  return inflightRequest;
}

export function isSelfMessage(senderId: string, entityId: string): boolean {
  if (!cachedSelfEntityId || !cachedNodeId) return false;
  if (senderId !== cachedSelfEntityId) return false;
  return entityId.startsWith(`hydris.chat.${cachedNodeId}.`);
}

export function getSelfLabel(): string | null {
  return cachedSelfLabel;
}

async function pushChatEntity(
  message: string,
  opts?: { recipientId?: string; replyTo?: string; reaction?: boolean },
) {
  const { nodeId } = await ensureLocalNode();
  const id = nextId(nodeId);

  const entity = create(EntitySchema, {
    id,
    chat: create(ChatComponentSchema, {
      sender: cachedSelfEntityId ?? nodeId,
      to: opts?.recipientId,
      message,
      replyTo: opts?.replyTo,
      reaction: opts?.reaction,
    }),
    lifetime: create(LifetimeSchema, { from: timestampNow() }),
  });

  const response = await worldClient.push({ changes: [entity] });
  if (!response.accepted) {
    throw new Error(response.debug || "Server rejected chat message");
  }
}

type SendChatState = { phase: "idle" } | { phase: "sending" } | { phase: "failed"; error: Error };

export function useSendChat() {
  const [state, setState] = useState<SendChatState>({ phase: "idle" });

  const send = async (text: string, opts: { recipientId?: string; replyTo?: string }) => {
    const trimmed = text.trim();

    if (!trimmed) return;

    setState({ phase: "sending" });

    try {
      await pushChatEntity(trimmed, opts);
    } catch (err) {
      const error = err instanceof Error ? err : new Error(String(err));
      setState({ phase: "failed", error });
      throw error;
    }

    setState({ phase: "idle" });
  };

  const sendMessage = (text: string, recipientId?: string) => send(text, { recipientId });
  const sendReply = (text: string, replyToId: string) => send(text, { replyTo: replyToId });

  return { sendMessage, sendReply, state, isPending: state.phase === "sending" };
}
