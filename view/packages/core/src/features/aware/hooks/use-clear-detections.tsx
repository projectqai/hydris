import { ConfirmDialog } from "@hydris/ui/dialogs/confirm-dialog";
import { toast } from "@hydris/ui/lib/sonner";
import { useState } from "react";

import { errorMessage } from "../../../lib/api/error-message";
import { useEntityMutation } from "../../../lib/api/use-entity-mutation";

export function useClearDetections() {
  const [pending, setPending] = useState(false);
  const { clearDetections } = useEntityMutation();

  const request = () => setPending(true);
  const cancel = () => setPending(false);

  const confirm = async () => {
    try {
      const expired = await clearDetections();
      toast.success(`Cleared ${expired} contact ${expired === 1 ? "report" : "reports"}`);
    } catch (err) {
      toast.error(errorMessage(err) || "Failed to clear contact reports");
    }

    setPending(false);
  };

  const dialog = pending ? (
    <ConfirmDialog
      visible
      title="Clear contact reports"
      message="Clear all contact reports? This cannot be undone."
      confirmLabel="Clear"
      destructive
      onCancel={cancel}
      onConfirm={confirm}
    />
  ) : null;

  return { request, dialog };
}
