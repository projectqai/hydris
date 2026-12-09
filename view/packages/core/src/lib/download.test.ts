import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

type NativeResponse = {
  respInfo: { status: number; headers: Record<string, string> };
  text: () => string;
};

const { platform, blobFetch, unlink, copyToMediaStore } = vi.hoisted(() => ({
  platform: { OS: "web" },
  blobFetch: vi.fn<() => Promise<NativeResponse> & { cancel: () => void }>(),
  unlink: vi.fn<(path: string) => Promise<void>>(),
  copyToMediaStore: vi.fn<() => Promise<string>>(),
}));

vi.mock("react-native", () => ({ Platform: platform }));

vi.mock("react-native-blob-util", () => ({
  default: {
    config: () => ({ fetch: blobFetch }),
    fs: {
      dirs: { CacheDir: "/cache" },
      stat: vi.fn(async () => ({ size: 4096 })),
      unlink,
    },
    MediaCollection: { copyToMediaStore },
  },
}));

const { streamDownload } = await import("./download");

const DIAGNOSTIC = {
  url: "http://node.test/diagnostic/export",
  method: "POST" as const,
  body: "{}",
  fallbackFilename: "hydris-diagnostic.mcap",
  parentFolder: "Hydris-Diagnostics",
  mimeType: "application/x-mcap",
};

afterEach(() => {
  vi.unstubAllGlobals();
});

describe("streamDownload on web", () => {
  const written: number[] = [];

  const out = {
    write: vi.fn(async (b: Uint8Array) => void written.push(...b)),
    close: vi.fn(async () => {}),
    abort: vi.fn(async () => {}),
  };

  const createWritable = vi.fn(async () => out);
  const remove = vi.fn(async () => {});

  beforeEach(() => {
    platform.OS = "web";
    written.length = 0;
    vi.clearAllMocks();
    vi.stubGlobal("window", {
      showSaveFilePicker: async () => ({ name: "dump-0412.mcap", createWritable, remove }),
    });
  });

  it("streams the answer into the chosen file and counts what came in", async () => {
    const answer = new ReadableStream<Uint8Array>({
      start(stream) {
        stream.enqueue(new Uint8Array([7, 1, 4]));
        stream.enqueue(new Uint8Array([9, 9, 2, 0, 5]));
        stream.close();
      },
    });

    const onProgress = vi.fn();

    vi.stubGlobal("fetch", async () => new Response(answer));

    await expect(streamDownload({ ...DIAGNOSTIC, onProgress })).resolves.toMatchObject({
      kind: "saved",
    });
    expect(written).toEqual([7, 1, 4, 9, 9, 2, 0, 5]);
    expect(onProgress.mock.calls).toEqual([[3], [8]]);
    expect(out.close).toHaveBeenCalledOnce();
  });

  it("throws the node's reason for a refused export and removes the empty file", async () => {
    vi.stubGlobal("fetch", async () => new Response("history is busy\n", { status: 503 }));

    await expect(streamDownload(DIAGNOSTIC)).rejects.toThrow(/^history is busy$/);
    expect(createWritable).not.toHaveBeenCalled();
    expect(remove).toHaveBeenCalledOnce();
  });

  it("Cancel removes what it wrote", async () => {
    const abort = new AbortController();

    const answer = new ReadableStream<Uint8Array>({
      start(stream) {
        stream.enqueue(new Uint8Array([3, 1]));
        abort.signal.addEventListener("abort", () =>
          stream.error(new DOMException("aborted", "AbortError")),
        );
      },
    });

    vi.stubGlobal("fetch", async () => new Response(answer));

    const done = streamDownload({
      ...DIAGNOSTIC,
      signal: abort.signal,
      onProgress: () => abort.abort(),
    });

    await expect(done).rejects.toThrow(/^aborted$/);
    expect(out.abort).toHaveBeenCalledOnce();
    expect(remove).toHaveBeenCalledOnce();
  });

  it.each([
    ["has no way to remove it", {}],
    ["fails to remove it", { remove: async () => Promise.reject(new DOMException("locked")) }],
  ])("says the file is incomplete when the browser %s", async (_, removal) => {
    vi.stubGlobal("window", {
      showSaveFilePicker: async () => ({ name: "dump-0412.mcap", createWritable, ...removal }),
    });
    vi.stubGlobal("fetch", async () => new Response("history is busy\n", { status: 503 }));

    await expect(streamDownload(DIAGNOSTIC)).rejects.toThrow(
      /^history is busy\. dump-0412\.mcap is incomplete$/,
    );
  });
});

describe("streamDownload on Android", () => {
  const TEMP = "/cache/hydris-diagnostic.mcap";

  function transfer() {
    const { promise, resolve, reject } = Promise.withResolvers<NativeResponse>();
    const cancel = vi.fn(() => reject(new Error("canceled")));

    blobFetch.mockReturnValue(Object.assign(promise, { cancel }));

    return { resolve, cancel };
  }

  beforeEach(() => {
    platform.OS = "android";
    blobFetch.mockReset();
    unlink.mockReset().mockResolvedValue();
    copyToMediaStore.mockReset().mockResolvedValue("content://media/downloads/1");
  });

  it("Cancel stops the transfer and removes what it wrote", async () => {
    const download = transfer();
    const abort = new AbortController();
    const done = streamDownload({ ...DIAGNOSTIC, signal: abort.signal });

    await vi.waitFor(() => expect(blobFetch).toHaveBeenCalledOnce());
    abort.abort();

    await expect(done).rejects.toThrow("canceled");
    expect(download.cancel).toHaveBeenCalledOnce();
    expect(unlink).toHaveBeenCalledWith(TEMP);
    expect(copyToMediaStore).not.toHaveBeenCalled();
  });

  it("throws the node's reason for a refused export and removes what it wrote", async () => {
    const download = transfer();
    const done = streamDownload(DIAGNOSTIC);

    download.resolve({
      respInfo: { status: 507, headers: {} },
      text: () => "no space left on device\n",
    });

    await expect(done).rejects.toThrow(/^no space left on device$/);
    expect(unlink).toHaveBeenCalledWith(TEMP);
    expect(copyToMediaStore).not.toHaveBeenCalled();
  });

  it("removes what it wrote when the move into Downloads fails", async () => {
    const download = transfer();
    const done = streamDownload(DIAGNOSTIC);

    copyToMediaStore.mockRejectedValue(new Error("MediaStore: permission denied"));
    download.resolve({
      respInfo: {
        status: 200,
        headers: { "Content-Disposition": 'attachment; filename="n1.mcap"' },
      },
      text: () => "",
    });

    await expect(done).rejects.toThrow("MediaStore: permission denied");
    expect(copyToMediaStore).toHaveBeenCalledWith(
      { name: "n1.mcap", parentFolder: "Hydris-Diagnostics", mimeType: "application/x-mcap" },
      "Download",
      TEMP,
    );
    expect(unlink).toHaveBeenCalledWith(TEMP);
  });
});
