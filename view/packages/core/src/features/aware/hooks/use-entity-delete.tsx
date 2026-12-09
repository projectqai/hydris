import { ConfirmDialog } from "@hydris/ui/dialogs/confirm-dialog";
import { toast } from "@hydris/ui/lib/sonner";
import type { Entity } from "@projectqai/proto/world";
import { type ReactNode, useState } from "react";

import { errorMessage } from "../../../lib/api/error-message";
import { useEntityMutation } from "../../../lib/api/use-entity-mutation";
import { getDeviceName } from "../../../lib/api/use-track-utils";

type DeleteState =
  | { phase: "idle" }
  | { phase: "confirming"; entity: Entity; title: string }
  | { phase: "sending"; entity: Entity; title: string };

const IDLE: DeleteState = { phase: "idle" };

export function useEntityDelete(onDeleted?: () => void): {
  readonly request: (entity: Entity, title: string) => void;
  readonly dialog: ReactNode;
} {
  const [state, setState] = useState<DeleteState>(IDLE);
  const { deleteDevice } = useEntityMutation();

  const request = (entity: Entity, title: string) =>
    setState({ phase: "confirming", entity, title });

  const cancel = () => setState((current) => (current.phase === "confirming" ? IDLE : current));
  const confirm = async () => {
    if (state.phase !== "confirming") return;

    const sending: DeleteState = { phase: "sending", entity: state.entity, title: state.title };
    const name = getDeviceName(sending.entity);

    setState(sending);

    try {
      await deleteDevice(sending.entity.id);
      toast.success(`Deleted ${name}`);
      onDeleted?.();
    } catch (err) {
      toast.error(errorMessage(err) || `Failed to delete ${name}`);
    }

    setState((current) => (current === sending ? IDLE : current));
  };

  const dialog =
    state.phase === "confirming" ? (
      <ConfirmDialog
        visible
        title={state.title}
        message={`Delete "${getDeviceName(state.entity)}"? This cannot be undone.`}
        confirmLabel="Delete"
        destructive
        onCancel={cancel}
        onConfirm={confirm}
      />
    ) : null;

  return { request, dialog };
}
