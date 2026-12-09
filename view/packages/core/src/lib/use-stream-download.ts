import { useCallback, useEffect, useRef } from "react";
import { create } from "zustand";

import {
  DownloadDismissed,
  streamDownload,
  type StreamDownloadOpts,
  type StreamDownloadResult,
} from "./download";

/** starting: requested but not yet under way, while the save dialog is open or the work before
 * it runs */
export type StreamDownloadPhase = "idle" | "starting" | "downloading" | "saving";

type StreamDownloadState = {
  phase: StreamDownloadPhase;
  bytes: number;
  cancel: (() => void) | null;
};

const IDLE: StreamDownloadState = { phase: "idle", bytes: 0, cancel: null };

/** A download outlives the view that started it, and the view shows it again when it reopens. */
export const useStreamDownloads = create<Record<string, StreamDownloadState>>()(() => ({}));

function update(name: string, change: Partial<StreamDownloadState>) {
  useStreamDownloads.setState((all) => ({ [name]: { ...(all[name] ?? IDLE), ...change } }));
}

type StartOpts = Omit<StreamDownloadOpts, "signal" | "onStart" | "onProgress" | "onSaving">;

async function startStreamDownload(
  name: string,
  opts: StartOpts,
): Promise<StreamDownloadResult | null> {
  if ((useStreamDownloads.getState()[name] ?? IDLE).phase !== "idle") return null;

  const abort = new AbortController();
  let told = 0;

  update(name, { phase: "starting", cancel: () => abort.abort() });

  try {
    return await streamDownload({
      ...opts,
      signal: abort.signal,
      onStart: () => update(name, { phase: "downloading", bytes: 0 }),
      // Chunks arrive thousands of times a second.
      onProgress: (n) => {
        const now = Date.now();

        if (now - told >= 200) {
          told = now;
          update(name, { bytes: n });
        }
      },
      onSaving: () => update(name, { phase: "saving" }),
    });
  } catch (err) {
    if (err instanceof DownloadDismissed || abort.signal.aborted) return null;

    throw err;
  } finally {
    update(name, IDLE);
  }
}

/** Follows the streamDownload called name: its phase, the bytes received (updated a few times a
 * second), and a cancel. `start` resolves to where the download went, or null when the save
 * dialog was dismissed, the download was cancelled or one by this name already runs. It throws
 * when the download fails. Call `start` from a click, because on web it opens the save dialog.
 * `stillShown` says whether the view that calls this hook is still on screen, since a download
 * can finish after it closed. */
export function useStreamDownload(name: string) {
  const { phase, bytes } = useStreamDownloads((all) => all[name] ?? IDLE);
  const shown = useRef(false);

  useEffect(() => {
    shown.current = true;

    return () => {
      shown.current = false;
    };
  }, []);

  const start = useCallback((opts: StartOpts) => startStreamDownload(name, opts), [name]);

  const cancel = useCallback(() => useStreamDownloads.getState()[name]?.cancel?.(), [name]);

  const stillShown = useCallback(() => shown.current, []);

  return { phase, bytes, start, cancel, stillShown };
}
