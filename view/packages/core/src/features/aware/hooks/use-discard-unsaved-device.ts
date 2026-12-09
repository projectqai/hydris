import { Code, ConnectError } from "@connectrpc/connect";
import { toast } from "@hydris/ui/lib/sonner";
import { useEffect } from "react";

import { errorMessage } from "../../../lib/api/error-message";
import { worldClient } from "../../../lib/api/world-client";
import { getLiveEntity } from "../store/entity-store";

export async function discardUnsavedDevice(id: string) {
  const live = getLiveEntity(id);

  // a reconnect refill may not have sent it again yet, and it may have been saved
  if (!live || live.config) return;

  try {
    // created live and never saved, so it is deleted even while a recorded instant shows
    await worldClient.expireEntity({ id });
  } catch (err) {
    if (err instanceof ConnectError && err.code === Code.NotFound) return;

    toast.error(errorMessage(err) || "Failed to delete device");
  }
}

export function useDiscardUnsavedDevice(entityId: string | undefined) {
  useEffect(() => {
    if (!entityId) return;

    return () => void discardUnsavedDevice(entityId);
  }, [entityId]);
}
