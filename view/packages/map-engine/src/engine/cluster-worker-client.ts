import { type ClusterAnswer, type ClusterRequest, requestTransfer } from "./cluster-logic";
import { CLUSTER_WORKER_CODE } from "./cluster-worker-code";

const RESTART_BACKOFF_FIRST_MS = 1000;
const RESTART_BACKOFF_MAX_MS = 30_000;
const UPTIME_TO_RESET_BACKOFF_MS = 60_000;

export type ClusterWorkerClient = {
  post: (request: ClusterRequest) => void;
  dispose: () => void;
};

export type ClusterWorkerEvents = {
  onAnswer: (answer: ClusterAnswer) => void;
  // the worker died, and no answer comes until a restarted one is up
  onDown: () => void;
  // a restarted worker holds nothing, so whatever was in flight is lost
  onUp: () => void;
};

// The cluster worker with its restart policy. It restarts at once after a first crash, then waits 1 s doubling
// to 30 s, and restarts at once again after a worker stayed up for 60 s.
export function createClusterWorkerClient(events: ClusterWorkerEvents): ClusterWorkerClient {
  const blob = new Blob([CLUSTER_WORKER_CODE], { type: "application/javascript" });
  const url = URL.createObjectURL(blob);
  let worker: Worker | null = null;
  let crashes = 0;
  let startedAt = 0;
  let retry: ReturnType<typeof setTimeout> | undefined;
  let disposed = false;

  const start = () => {
    const started = new Worker(url);
    startedAt = performance.now();

    started.onmessage = ({ data }: MessageEvent<ClusterAnswer>) => {
      if (worker === started) events.onAnswer(data);
    };

    started.onerror = (event) => {
      if (worker !== started) return;

      started.terminate();
      worker = null;
      events.onDown();

      if (performance.now() - startedAt >= UPTIME_TO_RESET_BACKOFF_MS) crashes = 0;

      const delay =
        crashes === 0
          ? 0
          : Math.min(RESTART_BACKOFF_FIRST_MS * 2 ** (crashes - 1), RESTART_BACKOFF_MAX_MS);

      crashes++;
      console.error(`cluster worker crashed, restart ${crashes} in ${delay} ms`, event);

      if (delay === 0) {
        restart();

        return;
      }

      retry = setTimeout(restart, delay);
    };

    worker = started;
  };

  const restart = () => {
    if (disposed) return;

    start();
    events.onUp();
  };

  start();

  return {
    post: (request) => worker?.postMessage(request, requestTransfer(request)),
    dispose: () => {
      disposed = true;
      clearTimeout(retry);
      worker?.terminate();
      worker = null;
      URL.revokeObjectURL(url);
    },
  };
}
