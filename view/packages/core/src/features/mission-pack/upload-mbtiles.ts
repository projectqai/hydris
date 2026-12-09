import { Code, ConnectError } from "@connectrpc/connect";
import { toast } from "@hydris/ui/lib/sonner";

import { errorMessage } from "../../lib/api/error-message";
import { worldClient } from "../../lib/api/world-client";
import { formatBytes } from "../../lib/format-bytes";
import type { PickedFile, useFilePicker } from "../../lib/use-file-picker";
import { ENGINE_ERROR, formatUploadProgress, uploadArtifact } from "./upload-artifact";

const MBTILES_CONTENT_TYPE = "application/vnd.mbtiles";
let importSequence = 0;

export async function importMbtilesFromPicker(
  pickFile: ReturnType<typeof useFilePicker>,
): Promise<boolean> {
  const [picked] = await pickFile({ accept: ".mbtiles" });

  if (!picked) return false;

  await uploadMbtiles(picked);

  return true;
}

const CONNECTION_FAILURE = "Check the connection to Hydris and try importing the map again.";
const INVALID_MAP = "Hydris could not open this map. Choose a valid MBTiles file and try again.";

// ConnectError.from keeps a failure that is not a ConnectError, such as a network error, as
// `cause`. Errors decoded from a reply have none. Timeouts and cancels also have none.
function isEngineReply(err: ConnectError) {
  return (
    err.cause === undefined && err.code !== Code.DeadlineExceeded && err.code !== Code.Canceled
  );
}

export async function uploadMbtiles(picked: PickedFile): Promise<void> {
  const entityId = `tileset.${Date.now()}.${importSequence++}`;
  const name = picked.kind === "web" ? picked.file.name : picked.name;
  const size = picked.kind === "web" ? picked.file.size : picked.size;
  const label = name.replace(/\.mbtiles$/i, "") || name;
  const controller = new AbortController();
  let uploadStarted = false;
  let imported = false;
  let settled = false;
  let failure = "";

  const loadingOptions = {
    id: entityId,
    duration: Infinity,
    dismissible: false,
    action: {
      label: "Cancel",
      onClick: (event?: { preventDefault: () => void }) => {
        event?.preventDefault();

        if (settled || controller.signal.aborted) return;

        controller.abort();
        toast.loading("Cancelling import…", {
          ...loadingOptions,
          description: label,
          action: undefined,
        });
      },
    },
  };

  toast.loading(`Importing ${label}…`, {
    ...loadingOptions,
    description: size !== undefined && size > 0 ? formatBytes(size) : "Waiting for transfer…",
  });

  try {
    if (!/\.mbtiles$/i.test(name)) {
      failure = "Choose an offline map with the .mbtiles extension.";

      return;
    }

    if (size === 0) {
      failure = "This file is empty. Choose a valid MBTiles map.";

      return;
    }

    uploadStarted = true;

    await uploadArtifact(picked, {
      id: entityId,
      label,
      contentType: MBTILES_CONTENT_TYPE,
      signal: controller.signal,
      onProgress: (sent, total) => {
        const description = formatUploadProgress(sent, total);
        const finishing = total !== undefined && sent >= total;
        const title = finishing ? "Finishing import…" : `Importing ${label}…`;

        toast.loading(title, {
          ...loadingOptions,
          description: finishing ? `${label}\n${description}` : description,
        });
      },
    });

    if (controller.signal.aborted) return;

    toast.loading("Finishing import…", { ...loadingOptions, description: label });
    const { entity } = await worldClient.getEntity({ id: entityId }, { signal: controller.signal });

    if (controller.signal.aborted) return;

    const artifact = entity?.artifact;

    if (
      !artifact?.sha256 ||
      artifact.sizeBytes === undefined ||
      artifact.sizeBytes <= 0n ||
      (size !== undefined && artifact.sizeBytes !== BigInt(size))
    ) {
      failure = "The uploaded map is incomplete. Try importing the file again.";

      return;
    }

    if (entity?.mapLayer?.source.case !== "tiles" || !entity.mapLayer.source.value.url) {
      failure = INVALID_MAP;

      return;
    }

    imported = true;
  } catch (err) {
    if (!controller.signal.aborted) {
      console.error("[mbtiles] import failed", { entityId, error: err });

      if (err instanceof ConnectError && isEngineReply(err)) {
        failure = errorMessage(err) || INVALID_MAP;
      } else if (err instanceof Error && err.name === ENGINE_ERROR) {
        failure = err.message;
      } else {
        failure = CONNECTION_FAILURE;
      }
    }
  } finally {
    settled = true;
    const cleanup: Promise<unknown>[] = [];

    if (uploadStarted && !imported) {
      cleanup.push(worldClient.expireEntity({ id: entityId }, { timeoutMs: 10_000 }));
      toast.loading("Cleaning up import…", {
        ...loadingOptions,
        description: label,
        action: undefined,
      });
    }

    const results = await Promise.allSettled(cleanup);
    let cleanupFailed = false;

    for (const result of results) {
      if (result.status !== "rejected") continue;

      const error: unknown = result.reason;

      if (error instanceof ConnectError && error.code === Code.NotFound) continue;

      cleanupFailed = true;
      console.error("[mbtiles] cleanup failed", { entityId, error });
    }

    const options = {
      id: entityId,
      action: { label: "Dismiss", onClick: () => toast.dismiss(entityId) },
      dismissible: true,
      duration: 8000,
    };

    const cleanupWarning = cleanupFailed
      ? " Hydris could not finish cleaning up, so a partial import may remain."
      : "";

    if (imported) {
      toast.success(`Map ${label} loaded`, options);
    } else if (controller.signal.aborted) {
      toast.info("Import cancelled", {
        ...options,
        description: cleanupWarning ? `${label}.${cleanupWarning}` : label,
      });
    } else {
      toast.error(`Could not import ${label}`, {
        ...options,
        description: `${failure}${cleanupWarning}`,
      });
    }
  }
}
