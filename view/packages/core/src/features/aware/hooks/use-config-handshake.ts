import { toast } from "@hydris/ui/lib/sonner";
import type { ConfigurableComponent } from "@projectqai/proto/world";
import { useEffect, useState } from "react";

import { errorMessage } from "../../../lib/api/error-message";
import { formatConfigurableState } from "../utils/format-entity";

export const HANDSHAKE_TIMEOUT_MS = 30_000;

type HandshakeOptions = { appliedMessage?: string; onApplied?: () => void };

type Phase =
  | { kind: "idle" }
  | { kind: "sending"; earlierOverdueVersion?: bigint }
  | { kind: "awaiting"; version: bigint }
  | { kind: "overdue"; version: bigint };

// writers other than the shared controller stamp applied_version with a non-final state
export function answersPush({ appliedVersion }: ConfigurableComponent, version: bigint) {
  return appliedVersion >= version;
}

export function toastPushFailure(err: unknown) {
  toast.error(errorMessage(err) || "Push failed");
}

function overdueVersion(phase: Phase) {
  if (phase.kind === "overdue") return phase.version;

  return phase.kind === "sending" ? phase.earlierOverdueVersion : undefined;
}

function awaitedVersion(phase: Phase) {
  return phase.kind === "awaiting" ? phase.version : overdueVersion(phase);
}

export function useConfigHandshake(
  configurable: ConfigurableComponent | undefined,
  { appliedMessage = "Config applied", onApplied }: HandshakeOptions = {},
) {
  const [phase, setPhase] = useState<Phase>({ kind: "idle" });

  useEffect(() => {
    const version = awaitedVersion(phase);

    if (version === undefined || !configurable || !answersPush(configurable, version)) return;

    setPhase(phase.kind === "sending" ? { kind: "sending" } : { kind: "idle" });

    const { label, severity } = formatConfigurableState(configurable.state);
    const options = { description: configurable.error };

    if (severity === "success") {
      toast.success(appliedMessage);
      onApplied?.();
    } else if (severity === "alert") {
      toast.error(label, options);
    } else {
      toast(label, options);
    }
  }, [phase, configurable, appliedMessage, onApplied]);

  useEffect(() => {
    if (phase.kind !== "awaiting") return;

    const t = setTimeout(
      () => setPhase({ kind: "overdue", version: phase.version }),
      HANDSHAKE_TIMEOUT_MS,
    );

    return () => clearTimeout(t);
  }, [phase]);

  const overdue = overdueVersion(phase);

  const push = async (send: () => Promise<{ version: bigint }>) => {
    setPhase((current) => ({ kind: "sending", earlierOverdueVersion: overdueVersion(current) }));

    try {
      const { version } = await send();

      setPhase({ kind: "awaiting", version });

      return true;
    } catch (err) {
      toastPushFailure(err);

      setPhase((current) => {
        const earlier = overdueVersion(current);

        return earlier === undefined ? { kind: "idle" } : { kind: "overdue", version: earlier };
      });

      return false;
    }
  };

  return {
    busy: phase.kind === "sending" || phase.kind === "awaiting",
    overdue: overdue !== undefined && !!configurable && !answersPush(configurable, overdue),
    push,
  };
}
