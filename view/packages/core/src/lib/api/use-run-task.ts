import { Code, ConnectError } from "@connectrpc/connect";
import { toast } from "@hydris/ui/lib/sonner";
import type { TaskExecutionTarget } from "@projectqai/proto/tasking";
import { TaskStatus } from "@projectqai/proto/world";
import { useRef, useState } from "react";

import {
  assertShowingLive,
  getLiveEntity,
  useEntityStore,
} from "../../features/aware/store/entity-store";
import { errorMessage } from "./error-message";
import { isFresherThan, toastOutcome } from "./task-outcomes";
import { getTaskableLabel, timestampToMs } from "./use-track-utils";
import { worldClient } from "./world-client";

async function runTask(entityId: string, target?: TaskExecutionTarget, successToast?: string) {
  assertShowingLive();

  const taskable = getLiveEntity(entityId);
  const response = await worldClient.runTask({ entityId, target });

  if (response.status === TaskStatus.TaskStatusFailed) {
    throw new Error(response.humanReadableReason || "Task failed");
  }

  if (response.status === TaskStatus.TaskStatusInvalid) {
    throw new Error(response.humanReadableReason || "Invalid task request");
  }

  toastOutcome(response.executionId || entityId, {
    label: taskable ? getTaskableLabel(taskable) : entityId,
    since: taskable?.lifetime?.fresh,
    successToast,
  });

  return response;
}

export function useRunTask({ successToast }: { successToast?: string } = {}) {
  return {
    runTask: (entityId: string, target?: TaskExecutionTarget) =>
      runTask(entityId, target, successToast),
  };
}

type StartedRun = { executionId: string; since: number };

// The request returns before its run reaches the store, so the run is awaited until it arrives.
// A run that shows up and is removed later, e.g. cleared by an operator or dropped by the engine
// to make room for newer runs, is not awaited forever.
type AwaitedRun = { run: StartedRun; seen: boolean };

type RunPhase =
  | { kind: "idle" }
  | { kind: "requesting"; cancelHeld: boolean }
  | ({ kind: "awaiting" } & AwaitedRun)
  | {
      kind: "cancelling";
      executionId: string;
      cancelledBeforeArrival: boolean;
      awaiting?: AwaitedRun;
    };

type Sighting = "missing" | "stale" | "arrived";

type RunEvent =
  | { type: "request" }
  | { type: "requestFailed" }
  | { type: "requestAccepted"; run: StartedRun }
  | { type: "cancelHeld" }
  | { type: "cancelSent"; executionId: string }
  | { type: "cancelFailed"; executionId: string }
  | { type: "cancelAccepted"; executionId: string; inStore: boolean };

const IDLE: RunPhase = { kind: "idle" };

function awaitedRun(phase: RunPhase): AwaitedRun | undefined {
  if (phase.kind === "awaiting") return phase;

  return phase.kind === "cancelling" ? phase.awaiting : undefined;
}

function settle(awaited: AwaitedRun, sighting: Sighting | undefined): AwaitedRun | undefined {
  if (sighting === "arrived") return undefined;

  if (sighting === "missing") return awaited.seen ? undefined : awaited;

  return awaited.seen ? awaited : { run: awaited.run, seen: true };
}

function awaitOrRest(awaited: AwaitedRun | undefined): RunPhase {
  return awaited ? { kind: "awaiting", ...awaited } : IDLE;
}

// `underway` is the run the control shows as underway. Before this screen's own request reaches the
// store, a cancel goes to the requested run. After that, it goes to `underway`.
function cancelTarget(awaited: AwaitedRun | undefined, underway: string | undefined) {
  return awaited?.run.executionId ?? underway;
}

function next(phase: RunPhase, event: RunEvent): RunPhase {
  switch (event.type) {
    case "request":
      return { kind: "requesting", cancelHeld: false };

    case "requestFailed":
      return phase.kind === "requesting" ? IDLE : phase;

    case "requestAccepted": {
      const awaiting = { run: event.run, seen: false };

      if (phase.kind === "requesting" && phase.cancelHeld) {
        return {
          kind: "cancelling",
          executionId: event.run.executionId,
          cancelledBeforeArrival: false,
          awaiting,
        };
      }

      return { kind: "awaiting", ...awaiting };
    }

    case "cancelHeld":
      return phase.kind === "requesting" ? { kind: "requesting", cancelHeld: true } : phase;

    case "cancelSent":
      return {
        kind: "cancelling",
        executionId: event.executionId,
        cancelledBeforeArrival: false,
        awaiting: awaitedRun(phase),
      };

    case "cancelFailed":
      if (phase.kind !== "cancelling" || phase.executionId !== event.executionId) return phase;

      return awaitOrRest(phase.awaiting);

    // A run cancelled before it reached the store arrives already ended, or not at all.
    case "cancelAccepted":
      if (phase.kind !== "cancelling" || phase.executionId !== event.executionId) return phase;

      return {
        kind: "cancelling",
        executionId: phase.executionId,
        cancelledBeforeArrival: !event.inStore,
      };
  }
}

function observe(
  phase: RunPhase,
  sighting: Sighting | undefined,
  underway: string | undefined,
): RunPhase | undefined {
  if (phase.kind === "awaiting") {
    const awaiting = settle(phase, sighting);

    return awaiting === phase ? undefined : awaitOrRest(awaiting);
  }

  if (phase.kind !== "cancelling") return undefined;

  const awaiting = phase.awaiting && settle(phase.awaiting, sighting);

  if (!phase.cancelledBeforeArrival && phase.executionId !== cancelTarget(awaiting, underway)) {
    return awaitOrRest(awaiting);
  }

  return awaiting === phase.awaiting ? undefined : { ...phase, awaiting };
}

function useSighting(awaited: AwaitedRun | undefined): Sighting | undefined {
  return useEntityStore(() => {
    if (awaited === undefined) return undefined;

    const entity = getLiveEntity(awaited.run.executionId);

    if (!entity) return "missing";

    return isFresherThan(entity, awaited.run.since) ? "arrived" : "stale";
  });
}

export function useRunTaskable(options?: { successToast?: string; underway?: string }) {
  const { cancel: cancelTask } = useCancelTask();
  const [stored, setPhase] = useState<RunPhase>(IDLE);
  // Resolves with the run's id once the engine has the run, or undefined if the request failed
  const request = useRef<Promise<string | undefined>>(undefined);
  const underway = options?.underway;
  const sighting = useSighting(awaitedRun(stored));
  const observed = observe(stored, sighting, underway);

  if (observed) setPhase(observed);

  const phase = observed ?? stored;
  const update = (event: RunEvent) => setPhase((current) => next(current, event));
  const awaited = awaitedRun(phase);
  const target = cancelTarget(awaited, underway);

  const cancelling =
    (phase.kind === "requesting" && phase.cancelHeld) ||
    (phase.kind === "cancelling" && phase.executionId === target);

  const start = async (taskableId: string, taskTarget: TaskExecutionTarget | undefined) => {
    const since = timestampToMs(getLiveEntity(taskableId)?.lifetime?.fresh);

    try {
      const response = await runTask(taskableId, taskTarget, options?.successToast);
      const executionId = response.executionId || taskableId;

      update({ type: "requestAccepted", run: { executionId, since } });

      return executionId;
    } catch (err) {
      if (err instanceof ConnectError && err.code === Code.AlreadyExists) {
        toast.warning(errorMessage(err));
      } else {
        toast.error(errorMessage(err) || "Task failed");
      }

      update({ type: "requestFailed" });

      return undefined;
    }
  };

  const run = async (taskableId: string, taskTarget?: TaskExecutionTarget) => {
    update({ type: "request" });
    request.current = start(taskableId, taskTarget);
    await request.current;
  };

  const send = async (executionId: string) => {
    if (!(await cancelTask(executionId))) {
      update({ type: "cancelFailed", executionId });

      return;
    }

    const inStore = getLiveEntity(executionId) !== undefined;

    update({ type: "cancelAccepted", executionId, inStore });
  };

  const requestCancel = async () => {
    if (cancelling) return;

    if (phase.kind === "requesting") {
      update({ type: "cancelHeld" });

      const executionId = await request.current;

      if (executionId !== undefined) await send(executionId);

      return;
    }

    if (target === undefined) return;

    update({ type: "cancelSent", executionId: target });
    await send(target);
  };

  const isPending = phase.kind === "requesting";

  return {
    run,
    isPending,
    // True from the request until its run arrives, so the control stays underway instead of at rest
    isStarting: isPending || awaited !== undefined,
    cancel: requestCancel,
    cancelling,
  };
}

export function useCancelTask() {
  const cancel = async (executionId: string) => {
    try {
      assertShowingLive();
      await worldClient.cancelTask({ executionId });

      return true;
    } catch (err) {
      toast.error(errorMessage(err) || "Cancel failed");

      return false;
    }
  };

  return { cancel };
}
