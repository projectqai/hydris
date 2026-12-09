import { create as createProto } from "@bufbuild/protobuf";
import { ArtifactComponentSchema, EntitySchema } from "@projectqai/proto/world";
import ReactNativeBlobUtil from "react-native-blob-util";

import { baseUrl, worldClient } from "../../lib/api/world-client";
import { formatBytes } from "../../lib/format-bytes";
import type { PickedFile } from "../../lib/use-file-picker";

export class HttpError extends Error {
  constructor(
    readonly status: number,
    text: string,
  ) {
    super(text.trim() || `HTTP ${status}`);
    this.name = "HttpError";
  }
}

export type PostFileOpts = {
  signal?: AbortSignal;
  /** share of the file sent, 0..1 */
  onUpload?: (sent: number) => void;
  /** all of the file is sent: the server works on it now */
  onSent?: () => void;
};

/** POSTs a picked file as the request body; resolves to the response text. */
export async function postFile(
  url: string,
  picked: PickedFile,
  contentType: string,
  opts: PostFileOpts = {},
): Promise<string> {
  if (picked.kind === "web") {
    // XHR, not fetch: fetch reports no upload progress
    return new Promise<string>((resolve, reject) => {
      if (opts.signal?.aborted) {
        reject(new DOMException("Aborted", "AbortError"));

        return;
      }

      const xhr = new XMLHttpRequest();

      xhr.open("POST", url);
      xhr.setRequestHeader("Content-Type", contentType);
      xhr.upload.onprogress = (e) => {
        if (e.lengthComputable) opts.onUpload?.(e.loaded / e.total);
      };
      xhr.upload.onload = () => opts.onSent?.();
      xhr.onload = () => {
        if (xhr.status >= 200 && xhr.status < 300) resolve(xhr.responseText);
        else reject(new HttpError(xhr.status, xhr.responseText));
      };
      xhr.onerror = () => reject(new Error("network error"));
      xhr.onabort = () => reject(new DOMException("Aborted", "AbortError"));
      const abort = () => xhr.abort();

      opts.signal?.addEventListener("abort", abort, { once: true });
      xhr.onloadend = () => opts.signal?.removeEventListener("abort", abort);
      xhr.send(picked.file);
    });
  }

  // blob-util takes the length from the file, or sends the file chunked when the length is unknown.
  // It is patched: it used InputStream.available(), which stops at 2 GB. Without a length, progress
  // is measured against the size the picker gave.
  const task = ReactNativeBlobUtil.fetch(
    "POST",
    url,
    { "Content-Type": contentType },
    ReactNativeBlobUtil.wrap(picked.uri),
  );

  // The last progress reports may never come. The response starting is what says the file is in.
  void task.uploadProgress({ interval: 250 }, (sent, total) => {
    const of = Number(total) > 0 ? Number(total) : (picked.size ?? 0);

    if (of > 0) opts.onUpload?.(Math.min(1, Number(sent) / of));
  });
  let sent = false;

  void task.progress({ interval: 250 }, () => {
    if (!sent) {
      sent = true;
      opts.onSent?.();
    }
  });

  const cancel = () => void task.cancel();

  opts.signal?.addEventListener("abort", cancel);

  try {
    const res = await task;
    const text = String(await res.text());
    const status = res.respInfo.status;

    if (status < 200 || status >= 300) throw new HttpError(status, text);

    return text;
  } finally {
    opts.signal?.removeEventListener("abort", cancel);
  }
}

type ArtifactOpts = { id: string; contentType: string };

type BlobOpts = ArtifactOpts & {
  signal?: AbortSignal;
  onProgress?: (sent: number, total?: number) => void;
};

export function formatUploadProgress(sent: number, total: number | undefined) {
  if (total === undefined) return `${formatBytes(sent)} transferred`;

  const percentage = Math.min(100, Math.floor((sent / total) * 100));

  return `${formatBytes(sent)} / ${formatBytes(total)} · ${percentage}%`;
}

export const ENGINE_ERROR = "EngineError";

function engineError(message: string) {
  return Object.assign(new Error(message), { name: ENGINE_ERROR });
}

function responseError(status: number, text: string) {
  return engineError(text.trim() || `HTTP ${status}`);
}

export async function pushArtifactEntity(opts: ArtifactOpts & { label?: string }): Promise<void> {
  const response = await worldClient.push({
    changes: [
      createProto(EntitySchema, {
        id: opts.id,
        label: opts.label,
        artifact: createProto(ArtifactComponentSchema, {
          id: opts.id,
          contentType: opts.contentType,
        }),
      }),
    ],
  });

  if (!response.accepted) throw engineError(response.debug || "Hydris rejected the artifact");
}

export async function uploadArtifactBlob(picked: PickedFile, opts: BlobOpts): Promise<void> {
  const { signal, onProgress } = opts;
  const url = `${baseUrl}/artifacts/${encodeURIComponent(opts.id)}`;

  if (picked.kind === "web") {
    const res = await fetch(url, {
      method: "POST",
      headers: { "Content-Type": opts.contentType },
      body: picked.file,
      signal,
    });

    if (!res.ok) throw responseError(res.status, await res.text());

    return;
  }

  const task = ReactNativeBlobUtil.fetch(
    "POST",
    url,
    { "Content-Type": opts.contentType },
    ReactNativeBlobUtil.wrap(picked.uri),
  );

  let settled = false;

  if (onProgress) {
    void task.uploadProgress({ interval: 250 }, (sent, total) => {
      if (signal?.aborted || settled) return;

      // Android sends progress as strings despite the declared number type.
      onProgress(Number(sent), Number(total) > 0 ? Number(total) : picked.size);
    });
  }

  const cancel = () => void task.cancel();

  signal?.addEventListener("abort", cancel, { once: true });

  try {
    const res = await task;
    const status = res.respInfo.status;

    if (status < 200 || status >= 300) throw responseError(status, await res.text());
  } finally {
    settled = true;
    signal?.removeEventListener("abort", cancel);
  }
}

export async function uploadArtifact(
  picked: PickedFile,
  opts: BlobOpts & { label?: string },
): Promise<void> {
  if (opts.signal?.aborted) throw new Error("Upload cancelled");

  // The push gets no abort signal, because a push that lands after the cleanup would recreate
  // the entity.
  await pushArtifactEntity(opts);

  if (opts.signal?.aborted) throw new Error("Upload cancelled");

  await uploadArtifactBlob(picked, opts);
}
