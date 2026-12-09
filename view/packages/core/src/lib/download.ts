import { Platform } from "react-native";
import ReactNativeBlobUtil from "react-native-blob-util";

import { errorMessage } from "./api/error-message";

function parseContentDispositionFilename(value: string | null): string | null {
  if (!value) return null;

  return value.match(/filename="([^"]+)"/)?.[1] ?? null;
}

export type StreamDownloadOpts = {
  url: string;
  /** GET by default. `body` holds JSON. */
  method?: "GET" | "POST";
  body?: string;
  fallbackFilename: string;
  parentFolder: string;
  mimeType: string;
  /** The file type for the save dialog. Without it the dialog offers any type. */
  description?: string;
  extension?: string;
  signal?: AbortSignal;
  /** Runs once the save location is known, before the request. It holds work that must not come
   * between the click and the save dialog, which opens only right after a click. */
  prepare?: () => Promise<void>;
  /** The download starts and its progress is followed from here. Not called when the browser
   * takes the download over. */
  onStart?: () => void;
  onProgress?: (bytes: number) => void;
  /** The download is complete and moves into Downloads (Android). */
  onSaving?: () => void;
};

/** Where a streamed download went: saved here as `name`, or handed to the browser, which tells
 * this code neither its progress nor a failure. */
export type StreamDownloadResult = { kind: "saved"; name: string } | { kind: "browser" };

type SaveHandle = {
  name: string;
  createWritable: () => Promise<{
    write: (b: Uint8Array) => Promise<void>;
    close: () => Promise<void>;
    abort: () => Promise<void>;
  }>;
  /** not in every browser that has the save dialog */
  remove?: () => Promise<void>;
};

type SavePicker = (opts: {
  suggestedName?: string;
  types?: { description: string; accept: Record<string, string[]> }[];
}) => Promise<SaveHandle>;

/** Thrown when the save dialog was dismissed. There is nothing to report. */
export class DownloadDismissed extends Error {
  constructor() {
    super("dismissed");
  }
}

// A form POST lets the browser download an attachment response itself while the page stays.
// The form targets a hidden frame so an error response does not replace the app.
function submitForDownload(url: string, body: string) {
  const name = `download-${Date.now()}`;
  const frame = document.createElement("iframe");
  frame.name = name;
  frame.style.display = "none";
  const form = document.createElement("form");
  form.method = "POST";
  form.action = url;
  form.target = name;
  const field = document.createElement("input");
  field.type = "hidden";
  field.name = "options";
  field.value = body;
  form.appendChild(field);
  document.body.append(frame, form);
  form.submit();
  form.remove();
  // The frame holds the download until the browser takes it over.
  setTimeout(() => frame.remove(), 60_000);
}

/** false when the browser has no way to remove the file, or fails to */
async function removeFile(handle: SaveHandle): Promise<boolean> {
  if (!handle.remove) return false;

  return handle.remove().then(
    () => true,
    () => false,
  );
}

/** Downloads an endpoint of any size to disk as it streams in, never holding it in memory.
 * On web, call it from a click, because the save dialog opens only right after one. A browser without the
 * save dialog (Firefox, Safari) downloads the file itself. Android streams to a cache file and
 * moves it into Downloads/<parentFolder>. Throws on a non-2xx status. */
export async function streamDownload(opts: StreamDownloadOpts): Promise<StreamDownloadResult> {
  if (Platform.OS === "web") {
    // SAFETY: the DOM types do not declare the save dialog, and the check below handles a browser
    // without it.
    const picker = (window as unknown as { showSaveFilePicker?: SavePicker }).showSaveFilePicker;

    if (!picker) {
      await opts.prepare?.();

      if (opts.method === "POST") {
        submitForDownload(opts.url, opts.body ?? "");

        return { kind: "browser" };
      }

      const a = document.createElement("a");
      a.href = opts.url;
      a.download = opts.fallbackFilename;
      document.body.appendChild(a);
      a.click();
      a.remove();

      return { kind: "browser" };
    }

    let handle: SaveHandle;

    try {
      const { description, extension } = opts;

      handle = await picker({
        suggestedName: opts.fallbackFilename,
        types:
          description && extension
            ? [{ description, accept: { [opts.mimeType]: [extension] } }]
            : undefined,
      });
    } catch (err) {
      if (err instanceof DOMException && err.name === "AbortError") throw new DownloadDismissed();

      throw err;
    }

    try {
      await opts.prepare?.();
      opts.onStart?.();

      const res = await fetch(opts.url, {
        method: opts.method ?? "GET",
        headers: opts.body !== undefined ? { "Content-Type": "application/json" } : undefined,
        body: opts.body,
        signal: opts.signal,
      });

      if (!res.ok || !res.body) {
        throw new Error((await res.text().catch(() => "")).trim() || `HTTP ${res.status}`);
      }

      const out = await handle.createWritable();
      const reader = res.body.getReader();
      let bytes = 0;

      try {
        for (;;) {
          const { done, value } = await reader.read();

          if (done) break;

          await out.write(value);
          bytes += value.length;
          opts.onProgress?.(bytes);
        }

        await out.close();
      } catch (err) {
        await out.abort().catch(() => {});
        throw err;
      }
    } catch (err) {
      // The save dialog made the file once a place was chosen, so it is empty or partial now.
      if (await removeFile(handle)) throw err;

      const reason = errorMessage(err) || String(err);

      throw new Error(`${reason}. ${handle.name} is incomplete`, { cause: err });
    }

    return { kind: "saved", name: handle.name };
  }

  const tempPath = `${ReactNativeBlobUtil.fs.dirs.CacheDir}/${opts.fallbackFilename}`;

  await opts.prepare?.();
  opts.onStart?.();

  const task = ReactNativeBlobUtil.config({ fileCache: true, path: tempPath }).fetch(
    opts.method ?? "GET",
    opts.url,
    opts.body !== undefined ? { "Content-Type": "application/json" } : undefined,
    opts.body,
  );

  const cancel = () => void task.cancel();

  opts.signal?.addEventListener("abort", cancel, { once: true });

  // blob-util reports no progress for a download of unknown size until it is done, and the
  // export's size is not known before it is written. Progress is the size of the file instead.
  const written = async () => {
    const st = await ReactNativeBlobUtil.fs.stat(tempPath).catch(() => null);

    if (st) opts.onProgress?.(Number(st.size));
  };

  const ticker = setInterval(() => void written(), 500);
  let res;

  try {
    res = await task;
  } catch (err) {
    await ReactNativeBlobUtil.fs.unlink(tempPath).catch(() => {});
    throw err;
  } finally {
    clearInterval(ticker);
    opts.signal?.removeEventListener("abort", cancel);
  }

  await written();
  const status = res.respInfo.status;

  if (status < 200 || status >= 300) {
    // blob-util writes the body to tempPath even on an error. Read it before the cleanup so the
    // engine's reason shows, not only the status.
    const detail = String(await Promise.resolve(res.text()).catch(() => "")).trim();
    await ReactNativeBlobUtil.fs.unlink(tempPath).catch(() => {});
    throw new Error(detail || `HTTP ${status}`);
  }

  const filename =
    parseContentDispositionFilename(res.respInfo.headers["Content-Disposition"] || null) ??
    opts.fallbackFilename;

  opts.onSaving?.();

  try {
    await ReactNativeBlobUtil.MediaCollection.copyToMediaStore(
      { name: filename, parentFolder: opts.parentFolder, mimeType: opts.mimeType },
      "Download",
      tempPath,
    );
  } finally {
    await ReactNativeBlobUtil.fs.unlink(tempPath).catch(() => {});
  }

  return { kind: "saved", name: `Downloads/${opts.parentFolder}/${filename}` };
}
