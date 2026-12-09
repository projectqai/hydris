import { Code, ConnectError } from "@connectrpc/connect";
import type { LayoutNode } from "@hydris/ui/layout/types";
import { toast } from "@hydris/ui/lib/sonner";
import type { TimeWindow } from "@hydris/ui/lib/time-window";

import { errorMessage } from "../../lib/api/error-message";
import { baseUrl, worldClient } from "../../lib/api/world-client";
import { num, str } from "../../lib/json-field";
import type { PickedFile } from "../../lib/use-file-picker";
import { layoutApplyMissionKitRef, layoutSnapshotRef } from "../aware/hooks/layout-snapshot";
import { PRESETS } from "../aware/presets";
import { showRecordedEnd, useHistoryStore } from "../aware/store/history-store";
import { useMissionKitStore } from "../aware/store/mission-kit-store";
import { HISTORY_IMPORT_AVAILABLE } from "./history-features";
import { type ReviewFile, useHistoryImportStore } from "./history-import-store";
import { useMissionHealthStore } from "./mission-health-store";
import { peekRecording } from "./peek-recording";
import { importQuery, importsNothing, isDerived, routingOf } from "./recording-landing";
import {
  formatUploadProgress,
  HttpError,
  postFile,
  pushArtifactEntity,
  uploadArtifactBlob,
} from "./upload-artifact";

export async function captureCurrentLayout(): Promise<void> {
  const snap = layoutSnapshotRef.current;
  const store = useMissionKitStore.getState();

  if (!store.nodeId) {
    await store.fetch();
  }

  const updates: Record<string, { name: string; tree: LayoutNode }> = {};

  for (const [presetId, tree] of Object.entries(snap.customTrees)) {
    const preset = PRESETS.find((p) => p.id === presetId);

    if (!preset) continue;

    updates[presetId] = { name: preset.name, tree };
  }

  if (Object.keys(updates).length === 0) return;

  await useMissionKitStore.getState().saveMany(updates);
}

function pickedFileName(picked: PickedFile): string {
  return picked.kind === "web" ? picked.file.name : picked.name;
}

/** The engine checks the content, so the extension is enough to pick the kind here. */
function packKind(fileName: string): "mission" | "diagnostic" | null {
  const name = fileName.toLowerCase();

  if (name.endsWith(".zip")) return "mission";

  if (name.endsWith(".mcap")) return "diagnostic";

  return null;
}

type ImportEnd = { kind: "done" } | { kind: "cancelled" } | { kind: "failed"; message: string };

type ImportStep = { kind: "validating" | "pushing" | "uploading" | "loading" } | ImportEnd;

function isCancellable(step: ImportStep) {
  return step.kind === "pushing" || step.kind === "uploading";
}

let importing = false;

/** Loads a mission pack or a diagnostic dump, replacing the world. */
export async function importMissionPack(picked: PickedFile): Promise<boolean> {
  if (importing) {
    toast.error("A mission pack is already loading");

    return false;
  }

  importing = true;

  try {
    return await runPackImport(picked);
  } finally {
    importing = false;
  }
}

async function runPackImport(picked: PickedFile): Promise<boolean> {
  let step: ImportStep = { kind: "validating" };

  const fileName = pickedFileName(picked);
  const kind = packKind(fileName);
  const id = `${kind ?? "mission"}.import.${Date.now()}`;
  const failedTitle = `Could not import ${fileName}`;

  const resultOptions = {
    id,
    action: { label: "Dismiss", onClick: () => toast.dismiss(id) },
    dismissible: true,
    duration: 8000,
  };

  if (!kind) {
    toast.error(failedTitle, {
      ...resultOptions,
      description: "Not a mission pack or diagnostic dump (.zip or .mcap expected)",
    });

    return false;
  }

  const contentType = kind === "mission" ? "application/zip" : "application/x-mcap";
  const controller = new AbortController();
  let cancelled = false;

  step = { kind: "pushing" };

  const loadingOptions = { id, duration: Infinity, dismissible: false };

  const cancelAction = {
    label: "Cancel",
    // On web, sonner closes a toast on its action unless the event is prevented.
    // This toast must stay to show the result.
    onClick: (event?: { preventDefault(): void }) => {
      event?.preventDefault();

      if (isCancellable(step)) {
        cancelled = true;
        controller.abort();
      }
    },
  };

  toast.loading("Uploading…", { ...loadingOptions, action: cancelAction });

  const advance = async (): Promise<ImportEnd> => {
    // The push gets no abort signal, because a push that lands after the cleanup would recreate
    // the entity.
    await pushArtifactEntity({ id, contentType });

    if (cancelled) return { kind: "cancelled" };

    step = { kind: "uploading" };
    await uploadArtifactBlob(picked, {
      id,
      contentType,
      signal: controller.signal,
      onProgress: (sent, total) => {
        toast.loading("Uploading…", {
          ...loadingOptions,
          action: cancelAction,
          description: formatUploadProgress(sent, total),
        });
      },
    });

    if (cancelled) return { kind: "cancelled" };

    step = { kind: "loading" };

    toast.loading(kind === "mission" ? "Loading mission…" : "Loading diagnostic dump…", {
      ...loadingOptions,
      action: undefined,
      description: undefined,
    });

    const result = await worldClient.loadMission({ artifactId: id });

    if (result.error) return { kind: "failed", message: result.error };

    return { kind: "done" };
  };

  try {
    step = await advance();
  } catch (err) {
    console.error("[mission-pack] import failed", err);
    step = cancelled
      ? { kind: "cancelled" }
      : { kind: "failed", message: errorMessage(err) || "Import failed" };
  }

  if (step.kind === "done") {
    await showLoadedMission(kind === "diagnostic" && HISTORY_IMPORT_AVAILABLE);

    toast.success(kind === "mission" ? "Mission loaded" : "Diagnostic dump loaded", resultOptions);

    return true;
  }

  const cleaned = await expireArtifact(id);

  if (step.kind === "cancelled") {
    toast.error("Cancelled", {
      ...resultOptions,
      description: cleaned ? undefined : CLEANUP_WARNING,
    });
  } else {
    toast.error(failedTitle, {
      ...resultOptions,
      description: cleaned ? step.message : `${step.message} ${CLEANUP_WARNING}`,
    });
  }

  return false;
}

/** The load already succeeded, so a failure here must not fail the import. */
async function showLoadedMission(replacedHistory: boolean): Promise<void> {
  try {
    await useMissionHealthStore.getState().refresh();
    await useMissionKitStore.getState().fetch();
    layoutApplyMissionKitRef.current?.();

    if (replacedHistory) await showRecordedEnd();
  } catch (err) {
    console.error("[mission-pack] could not show the loaded mission", err);
  }
}

const CLEANUP_WARNING = "Hydris could not finish cleaning up, so a partial import may remain.";

async function expireArtifact(id: string): Promise<boolean> {
  try {
    await worldClient.expireEntity({ id }, { timeoutMs: 10_000 });

    return true;
  } catch (err) {
    if (err instanceof ConnectError && err.code === Code.NotFound) return true;

    console.error("[mission-pack] could not remove the import artifact", err);

    return false;
  }
}

/** Reads each recording's summary so the operator can choose what to import, then merges the files
 * into the recorded history one at a time as each is sent. The live world is untouched. */
export async function importIntoHistory(picked: PickedFile[]): Promise<void> {
  if (!picked.length || picked.some((p) => packKind(pickedFileName(p)) !== "diagnostic")) {
    toast.error("Not a recording (.mcap expected)");

    return;
  }

  const store = useHistoryImportStore;
  const { phase } = store.getState();

  if (phase === "importing" || phase === "finishing") {
    toast.error("An import into history is running; wait for it to finish");

    return;
  }

  store.setState({
    phase: "reading",
    review: [],
    confirm: null,
    file: pickedFileName(picked[0]!),
    count: picked.length,
    error: undefined,
    startedAt: Date.now(),
    cancel: null,
  });

  const review = await Promise.all(
    picked.map(async (p): Promise<ReviewFile> => {
      const name = pickedFileName(p);
      let summary: Awaited<ReturnType<typeof peekRecording>>;

      try {
        summary = await peekRecording(p);
      } catch (err) {
        console.warn("[history] could not read the recording's summary", err);

        return {
          name,
          routing: null,
          attachments: 0,
          channels: null,
          unreadable: errorMessage(err) || String(err),
        };
      }

      const ms = (ns?: bigint) => (ns ? Number(ns / 1_000_000n) : undefined);

      return {
        name,
        routing: routingOf(summary),
        start: ms(summary?.start),
        end: ms(summary?.end),
        attachments: summary?.attachments ?? 0,
        channels:
          summary?.channels.map((c) => {
            const derived = isDerived(c);

            return {
              topic: c.topic,
              schema: c.schema,
              messages: c.messages,
              derived,
              checked: !derived,
            };
          }) ?? null,
      };
    }),
  );

  store.setState({ phase: "review", review, confirm: () => void runHistoryImport(picked) });
}

type ImportResult = {
  messages?: number;
  historyFrom?: string;
  historyTo?: string;
  fileFrom?: string;
  fileTo?: string;
};

function readImportResult(json: string): ImportResult {
  const parsed: unknown = JSON.parse(json);

  if (typeof parsed !== "object" || parsed === null) return {};

  const r: {
    messages?: unknown;
    from?: unknown;
    to?: unknown;
    imported_from?: unknown;
    imported_to?: unknown;
  } = parsed;

  return {
    messages: num(r.messages),
    historyFrom: str(r.from),
    historyTo: str(r.to),
    fileFrom: str(r.imported_from),
    fileTo: str(r.imported_to),
  };
}

async function runHistoryImport(picked: PickedFile[]): Promise<void> {
  const store = useHistoryImportStore;
  const controller = new AbortController();

  store.setState({
    phase: "importing",
    file: pickedFileName(picked[0]!),
    index: 0,
    count: picked.length,
    share: 0,
    messages: 0,
    from: undefined,
    to: undefined,
    error: undefined,
    startedAt: Date.now(),
    cancel: () => controller.abort(),
  });

  // The files merged so far stay merged when a later one fails.
  let messages = 0;
  let landed: TimeWindow | null = null;

  try {
    let last: ImportResult = {};

    for (const [index, p] of picked.entries()) {
      store.setState({ phase: "importing", file: pickedFileName(p), index, share: 0 });
      const chosen = store.getState().review[index];

      if (chosen && importsNothing(chosen)) continue;

      const query = chosen ? importQuery(chosen) : new URLSearchParams();

      const text = await postFile(`${baseUrl}/history/import?${query}`, p, "application/x-mcap", {
        signal: controller.signal,
        // The node stores the file as it arrives, so the share sent is how far the import is.
        onUpload: (share) => {
          if (store.getState().phase === "importing") store.setState({ share });
        },
        onSent: () => store.setState({ phase: "finishing", share: -1 }),
      });

      last = readImportResult(text);
      messages += last.messages ?? 0;

      if (last.fileFrom && last.fileTo) {
        const from = Date.parse(last.fileFrom);
        const to = Date.parse(last.fileTo);

        landed = landed
          ? { from: Math.min(landed.from, from), to: Math.max(landed.to, to) }
          : { from, to };
      }
    }

    store.setState({
      phase: "done",
      share: 1,
      messages,
      from: last.historyFrom,
      to: last.historyTo,
      cancel: null,
    });
  } catch (err) {
    console.error("[history] import failed", err);
    store.setState({
      phase: "error",
      messages,
      error: controller.signal.aborted
        ? "Cancelled"
        : err instanceof HttpError && err.status === 413
          ? `Too large for the history: nothing of ${store.getState().file} was kept. An import ` +
            "must fit in the storage budget less the local recording."
          : err instanceof Error
            ? err.message
            : String(err),
      cancel: null,
    });
  } finally {
    await useHistoryStore.getState().refresh();
  }

  // after the refresh, so the timeline may reach back to the imports
  if (landed) useHistoryStore.getState().setRange(landed);
}

const missionPack = { importPack: importMissionPack, importIntoHistory };

export function useMissionPack() {
  return missionPack;
}
