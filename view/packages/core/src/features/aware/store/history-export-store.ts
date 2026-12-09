import { toast } from "@hydris/ui/lib/sonner";
import { create } from "zustand";

import { errorMessage } from "../../../lib/api/error-message";
import { baseUrl } from "../../../lib/api/world-client";
import { DownloadDismissed, streamDownload } from "../../../lib/download";

/** A download of the recorded history. Its size is unknown until it is written, because the export
 * compresses as it goes, so the view shows how much came in. */
export type HistoryExportState = {
  phase: "idle" | "downloading" | "saving" | "done" | "cancelled" | "error";
  bytes: number;
  savedAs: string;
  error?: string;
  cancel: (() => void) | null;
  options: HistoryExportOptions;
};

/** What an export of the history holds. It holds every routing channel; the node does not say
 * which there are before it writes them. */
export type HistoryExportOptions = {
  /** video, images and audio written in Foxglove's schemas, to open there; still imports, without what those schemas lack */
  foxglove: boolean;
  /** the entities without routing too; when off, the node includes them only when nothing is
   * routed */
  internal: boolean;
};

/** The query of GET /history/export. Options that are off are left out, so the node's defaults
 * apply. */
export function exportQuery(o: HistoryExportOptions): URLSearchParams {
  const q = new URLSearchParams();

  if (o.foxglove) q.set("foxglove", "1");

  if (o.internal) q.set("internal", "1");

  return q;
}

export const useHistoryExportStore = create<HistoryExportState>()(() => ({
  phase: "idle",
  bytes: 0,
  savedAs: "",
  cancel: null,
  options: { foxglove: false, internal: false },
}));

/** Called when the export screen opens. An export that ended is not shown again, so the screen
 * starts from the operator's options. A running export stays. */
export function clearEndedExport() {
  const { phase } = useHistoryExportStore.getState();

  if (phase !== "done" && phase !== "cancelled" && phase !== "error") return;

  useHistoryExportStore.setState({ phase: "idle", bytes: 0, savedAs: "", error: undefined });
}

/** Downloads the recorded history and its artifact files as one .mcap, which "Import into
 * history" merges into a history again. Call it from a click: on web it asks where to save first.
 * show runs once this code follows the download, not when the browser took it over or the save
 * dialog was dismissed. */
export async function exportHistory(show?: () => void) {
  const store = useHistoryExportStore;
  const { phase } = store.getState();

  if (phase === "downloading" || phase === "saving") {
    show?.();

    return;
  }

  const query = exportQuery(store.getState().options);
  const controller = new AbortController();
  const stamp = new Date().toISOString().replace(/[:.]/g, "-");
  let shown = false;
  let lastToldAt = 0;
  let received = 0;

  const start = () => {
    shown = true;
    store.setState({
      phase: "downloading",
      bytes: 0,
      savedAs: "",
      error: undefined,
      cancel: () => controller.abort(),
    });
    show?.();
  };

  try {
    const res = await streamDownload({
      url: `${baseUrl}/history/export${query.size ? `?${query}` : ""}`,
      fallbackFilename: `hydris-history-${stamp}.mcap`,
      parentFolder: "Hydris-History",
      mimeType: "application/x-mcap",
      description: "MCAP recording",
      extension: ".mcap",
      signal: controller.signal,
      onStart: start,
      // chunks arrive thousands of times a second; the view is told a few times a second
      onProgress: (bytes) => {
        received = bytes;
        const now = Date.now();

        if (now - lastToldAt >= 200) {
          lastToldAt = now;
          store.setState({ bytes });
        }
      },
      onSaving: () => store.setState({ phase: "saving", cancel: null }),
    });

    if (res.kind === "browser") {
      toast.info("Export started: history");

      return;
    }

    store.setState({ phase: "done", bytes: received, savedAs: res.name, cancel: null });
  } catch (err) {
    if (err instanceof DownloadDismissed) return;

    if (controller.signal.aborted) {
      store.setState({ phase: "cancelled", cancel: null });

      return;
    }

    const error = errorMessage(err) || String(err);

    if (!shown) {
      toast.error(`History export failed: ${error}`);

      return;
    }

    store.setState({ phase: "error", error, cancel: null });
  }
}
