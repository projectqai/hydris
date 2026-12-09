import { create } from "@bufbuild/protobuf";
import { timestampFromMs } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import type { LayoutNode } from "@hydris/ui/layout/types";
import {
  HistoryHistogramResponseSchema,
  HistoryRangeResponseSchema,
  HistoryReplayResponseSchema,
} from "@projectqai/proto/history";
import type { EntityChangeResponse } from "@projectqai/proto/world";
import {
  EntityChangeResponseSchema,
  ExpireEntityResponseSchema,
  LoadMissionResponseSchema,
} from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import type { PickedFile } from "../../lib/use-file-picker";
import { HISTORY_IMPORT_AVAILABLE } from "./history-features";

type NativeResponse = { respInfo: { status: number }; text: () => Promise<string> };

type NativeTask = Promise<NativeResponse> & {
  cancel: () => void;
  uploadProgress?: () => void;
  progress?: () => void;
};

const { blobFetch, fsSlice, fsReadFile } = vi.hoisted(() => {
  globalThis.requestAnimationFrame = (cb) => Number(setTimeout(() => cb(performance.now()), 16));
  globalThis.cancelAnimationFrame = (handle) => clearTimeout(handle);

  return {
    blobFetch: vi.fn<() => NativeTask>(),
    fsSlice: vi.fn<(path: string, dest: string, start: number, end: number) => Promise<void>>(),
    fsReadFile: vi.fn<(path: string, encoding: string) => Promise<string>>(),
  };
});

vi.mock("react-native", () => ({
  Platform: { OS: "web" },
}));

vi.mock("react-native-blob-util", () => ({
  default: {
    fetch: blobFetch,
    config: vi.fn(),
    wrap: vi.fn(),
    fs: {
      dirs: { CacheDir: "/tmp" },
      unlink: vi.fn(async () => {}),
      slice: fsSlice,
      readFile: fsReadFile,
    },
    MediaCollection: { copyToMediaStore: vi.fn() },
  },
}));

vi.mock("@hydris/ui/lib/sonner", () => ({
  toast: {
    error: vi.fn(),
    success: vi.fn(),
    info: vi.fn(),
    loading: vi.fn(),
  },
}));

vi.mock("../aware/presets", () => ({
  PRESETS: [
    { id: "inspect", name: "Inspect", root: { type: "pane", id: "p", content: { type: "empty" } } },
    { id: "watch", name: "Watch", root: { type: "pane", id: "p", content: { type: "empty" } } },
  ],
}));

vi.mock("../../lib/api/world-client", () => ({
  baseUrl: "http://localhost:50051",
  worldClient: {
    push: vi.fn().mockResolvedValue({ accepted: true }),
    getLocalNode: vi.fn().mockResolvedValue({ entity: { id: "node.test" }, nodeId: "node.test" }),
    listEntities: vi.fn(),
    watchEntities: vi.fn(),
    getEntity: vi.fn(),
    loadMission: vi.fn(),
    expireEntity: vi.fn(),
  },
  historyClient: {
    range: vi.fn(),
    histogram: vi.fn(),
    replay: vi.fn(),
    lanes: vi.fn(),
  },
}));

const { historyClient, worldClient } = await import("../../lib/api/world-client");
const { mcapTestFile } = await import("../../lib/mcap-test-file");
const { toast } = await import("@hydris/ui/lib/sonner");
const { layoutSnapshotRef } = await import("../aware/hooks/layout-snapshot");
const { playhead, useHistoryStore } = await import("../aware/store/history-store");
const { useMissionKitStore } = await import("../aware/store/mission-kit-store");
const { useHistoryImportStore } = await import("./history-import-store");

const { captureCurrentLayout, importIntoHistory, importMissionPack } =
  await import("./use-mission-pack");

const NODE_ID = "node.test";

const inspectTree: LayoutNode = {
  type: "pane",
  id: "inspect-map",
  content: { type: "component", componentId: "mapPane" },
};

const watchTree: LayoutNode = {
  type: "split",
  direction: "vertical",
  ratio: 0.37,
  first: { type: "pane", id: "watch-map", content: { type: "component", componentId: "mapPane" } },
  second: { type: "pane", id: "watch-camera", content: { type: "camera", entityId: "camera-2" } },
};

const initialSnapshot = layoutSnapshotRef.current;

describe("captureCurrentLayout", () => {
  beforeEach(() => {
    vi.mocked(worldClient.push).mockClear();
    useMissionKitStore.getState().reset();
    useMissionKitStore.setState({ nodeId: NODE_ID });
    layoutSnapshotRef.current = {
      activePresetId: "inspect",
      tree: inspectTree,
      isModified: false,
      customTrees: {},
    };
  });

  afterEach(() => {
    layoutSnapshotRef.current = initialSnapshot;
    useMissionKitStore.getState().reset();
  });

  it("pushes the name and tree of every customized preset, including inactive ones", async () => {
    layoutSnapshotRef.current = {
      activePresetId: "inspect",
      tree: inspectTree,
      isModified: true,
      customTrees: {
        inspect: inspectTree,
        watch: watchTree,
      },
    };

    await captureCurrentLayout();

    expect(worldClient.push).toHaveBeenCalledOnce();
    const pushArg = vi.mocked(worldClient.push).mock.calls[0]![0];
    const pushedLayouts = pushArg.changes?.[0]?.device?.node?.mission?.layouts ?? {};
    expect(
      Object.fromEntries(
        Object.entries(pushedLayouts).map(([id, serialized]) => [id, JSON.parse(serialized)]),
      ),
    ).toEqual({
      inspect: { name: "Inspect", tree: inspectTree },
      watch: { name: "Watch", tree: watchTree },
    });
  });
});

describe("importMissionPack", () => {
  const webPack: PickedFile = { kind: "web", file: new File(["PK"], "harbour.zip") };

  const nativePack: PickedFile = {
    kind: "native",
    uri: "file:///sdcard/harbour.zip",
    name: "harbour.zip",
  };

  const webFetch = vi.fn<(url: string, init?: Parameters<typeof fetch>[1]) => Promise<Response>>();
  const accepted = create(EntityChangeResponseSchema, { accepted: true });

  function nativeTask() {
    const { promise, resolve, reject } = Promise.withResolvers<NativeResponse>();
    const cancel = vi.fn(() => reject(new Error("canceled")));

    return {
      task: Object.assign(promise, { cancel, uploadProgress: vi.fn() }),
      cancel,
      succeed: () => resolve({ respInfo: { status: 200 }, text: async () => "" }),
    };
  }

  function pressCancel() {
    const action = vi.mocked(toast.loading).mock.calls[0]?.[1]?.action;

    if (typeof action !== "object" || action === null || !("onClick" in action)) {
      throw new Error("the Uploading toast has no Cancel action");
    }

    action.onClick();
  }

  function pushedArtifactId(): string | undefined {
    return vi.mocked(worldClient.push).mock.calls[0]?.[0].changes?.[0]?.id;
  }

  beforeEach(() => {
    vi.mocked(worldClient.push).mockReset().mockResolvedValue(accepted);
    vi.mocked(worldClient.loadMission)
      .mockReset()
      .mockResolvedValue(create(LoadMissionResponseSchema));
    vi.mocked(worldClient.expireEntity)
      .mockReset()
      .mockResolvedValue(create(ExpireEntityResponseSchema));
    vi.mocked(toast.loading).mockReset().mockReturnValue("import-toast");
    vi.mocked(toast.error).mockReset();
    vi.mocked(toast.success).mockReset();
    blobFetch.mockReset();
    webFetch.mockReset().mockImplementation(async (_url, init) => {
      if (init?.signal?.aborted) throw new DOMException("aborted", "AbortError");

      return new Response(null, { status: 200 });
    });
    vi.stubGlobal("fetch", webFetch);
    vi.spyOn(console, "error").mockImplementation(() => {});
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("loads the pack and leaves the artifact to the engine's reset", async () => {
    await expect(importMissionPack(webPack)).resolves.toBe(true);

    expect(worldClient.loadMission).toHaveBeenCalledWith({ artifactId: pushedArtifactId() });
    // sonner merges an update into the shown toast, so only an explicit `action: undefined` removes Cancel
    expect(vi.mocked(toast.loading).mock.lastCall).toStrictEqual([
      "Loading mission…",
      {
        id: pushedArtifactId(),
        duration: Infinity,
        dismissible: false,
        action: undefined,
        description: undefined,
      },
    ]);
    expect(toast.success).toHaveBeenCalledWith(
      "Mission loaded",
      expect.objectContaining({ id: pushedArtifactId() }),
    );
    expect(worldClient.expireEntity).not.toHaveBeenCalled();
  });

  it.each([
    ["native", nativePack, blobFetch],
    ["web", webPack, webFetch],
  ] as const)(
    "%s: Cancel while the entity is pushed stops before the upload and removes the artifact",
    async (_platform, pack, upload) => {
      const push = Promise.withResolvers<EntityChangeResponse>();

      vi.mocked(worldClient.push).mockReturnValueOnce(push.promise);

      const result = importMissionPack(pack);

      pressCancel();
      push.resolve(accepted);

      await expect(result).resolves.toBe(false);
      expect(upload).not.toHaveBeenCalled();
      expect(worldClient.loadMission).not.toHaveBeenCalled();
      expect(worldClient.expireEntity).toHaveBeenCalledWith(
        { id: pushedArtifactId() },
        { timeoutMs: 10_000 },
      );
      expect(toast.error).toHaveBeenCalledWith(
        "Cancelled",
        expect.objectContaining({ id: pushedArtifactId(), description: undefined }),
      );
    },
  );

  it("web: Cancel during the upload aborts it and removes the artifact", async () => {
    webFetch.mockImplementationOnce(
      (_url, init) =>
        new Promise((_resolve, reject) => {
          init?.signal?.addEventListener("abort", () =>
            reject(new DOMException("aborted", "AbortError")),
          );
        }),
    );

    const result = importMissionPack(webPack);

    await vi.waitFor(() => expect(webFetch).toHaveBeenCalledOnce());
    pressCancel();

    await expect(result).resolves.toBe(false);
    expect(worldClient.loadMission).not.toHaveBeenCalled();
    expect(worldClient.expireEntity).toHaveBeenCalledWith(
      { id: pushedArtifactId() },
      { timeoutMs: 10_000 },
    );
    expect(toast.error).toHaveBeenCalledWith(
      "Cancelled",
      expect.objectContaining({ id: pushedArtifactId(), description: undefined }),
    );
  });

  it("native: Cancel during the upload cancels the transfer and removes the artifact", async () => {
    const upload = nativeTask();

    blobFetch.mockReturnValueOnce(upload.task);

    const result = importMissionPack(nativePack);

    await vi.waitFor(() => expect(blobFetch).toHaveBeenCalledOnce());
    pressCancel();

    await expect(result).resolves.toBe(false);
    expect(upload.cancel).toHaveBeenCalledOnce();
    expect(worldClient.loadMission).not.toHaveBeenCalled();
    expect(worldClient.expireEntity).toHaveBeenCalledWith(
      { id: pushedArtifactId() },
      { timeoutMs: 10_000 },
    );
    expect(toast.error).toHaveBeenCalledWith(
      "Cancelled",
      expect.objectContaining({ id: pushedArtifactId(), description: undefined }),
    );
  });

  it("removes the artifact when the engine rejects the pack", async () => {
    vi.mocked(worldClient.loadMission).mockRejectedValueOnce(
      new ConnectError("mission pack has no world.yaml", Code.InvalidArgument),
    );

    await expect(importMissionPack(webPack)).resolves.toBe(false);

    expect(worldClient.expireEntity).toHaveBeenCalledWith(
      { id: pushedArtifactId() },
      { timeoutMs: 10_000 },
    );
    expect(toast.error).toHaveBeenCalledWith(
      "Could not import harbour.zip",
      expect.objectContaining({
        id: pushedArtifactId(),
        description: "mission pack has no world.yaml",
      }),
    );
  });

  it("still reports the outcome when the artifact cannot be removed", async () => {
    vi.mocked(worldClient.loadMission).mockRejectedValueOnce(
      new Error("unpack: zip: not a valid zip file"),
    );
    vi.mocked(worldClient.expireEntity).mockRejectedValueOnce(new Error("engine unreachable"));

    await expect(importMissionPack(webPack)).resolves.toBe(false);

    expect(toast.error).toHaveBeenCalledWith(
      "Could not import harbour.zip",
      expect.objectContaining({
        description:
          "unpack: zip: not a valid zip file " +
          "Hydris could not finish cleaning up, so a partial import may remain.",
      }),
    );
  });

  it("refuses a second import while one runs, and takes the next one after the first fails", async () => {
    const push = Promise.withResolvers<EntityChangeResponse>();

    vi.mocked(worldClient.push).mockReturnValueOnce(push.promise);

    const first = importMissionPack(webPack);

    await expect(importMissionPack(nativePack)).resolves.toBe(false);
    expect(toast.error).toHaveBeenCalledWith("A mission pack is already loading");
    expect(worldClient.push).toHaveBeenCalledOnce();

    push.reject(new Error("engine unreachable"));
    await expect(first).resolves.toBe(false);

    await expect(importMissionPack(webPack)).resolves.toBe(true);
    expect(worldClient.push).toHaveBeenCalledTimes(2);
  });

  describe("a diagnostic dump, after the engine loaded it", () => {
    const HOUR = 60 * 60_000;
    const dump: PickedFile = { kind: "web", file: new File(["MCAP"], "dump-0412.mcap") };

    beforeEach(() => {
      vi.mocked(historyClient.histogram)
        .mockReset()
        .mockResolvedValue(create(HistoryHistogramResponseSchema, { bucketMs: 10_000 }));
      vi.mocked(historyClient.replay)
        .mockReset()
        .mockImplementation(async function* (req) {
          yield create(HistoryReplayResponseSchema, { at: req.at });
        });
      vi.mocked(historyClient.range).mockReset();
    });

    afterEach(() => {
      useHistoryStore.getState().setDragging(false);
      useHistoryStore.getState().goLive();
    });

    it("counts as loaded and keeps its artifact when the history does not answer", async () => {
      vi.mocked(historyClient.range).mockRejectedValue(
        new ConnectError("history is reopening", Code.Unavailable),
      );

      await expect(importMissionPack(dump)).resolves.toBe(true);

      expect(toast.success).toHaveBeenCalledWith(
        "Diagnostic dump loaded",
        expect.objectContaining({ id: pushedArtifactId() }),
      );
      expect(worldClient.expireEntity).not.toHaveBeenCalled();
    });

    it.skipIf(!HISTORY_IMPORT_AVAILABLE)(
      "puts the cursor at its end, though the replaced history began later",
      async () => {
        const now = Date.now();
        const dumpEnd = now - 2 * HOUR;

        vi.mocked(historyClient.range).mockResolvedValue(
          create(HistoryRangeResponseSchema, {
            min: timestampFromMs(now - 5 * HOUR),
            max: timestampFromMs(dumpEnd),
          }),
        );
        useHistoryStore.setState({ min: now - HOUR / 2 });
        useHistoryStore.getState().setDragging(true);

        await expect(importMissionPack(dump)).resolves.toBe(true);

        expect(playhead()).toBe(dumpEnd);
      },
    );
  });
});

describe("importIntoHistory", () => {
  const refresh = vi.fn(async () => {});

  function nativeRecording(name: string): PickedFile {
    return { kind: "native", uri: `content://media/${name}`, name, size: mcapTestFile().length };
  }

  function serveRecording(bytes: Uint8Array) {
    const slices = new Map<string, Uint8Array>();

    fsSlice.mockImplementation(async (_path, dest, start, end) => {
      slices.set(dest, bytes.slice(start, end));
    });
    fsReadFile.mockImplementation(async (path) =>
      Buffer.from(slices.get(path)!).toString("base64"),
    );
  }

  function historyUpload() {
    const { promise, resolve, reject } = Promise.withResolvers<NativeResponse>();
    const cancel = vi.fn(() => reject(new Error("canceled")));

    return {
      task: Object.assign(promise, { cancel, uploadProgress: vi.fn(), progress: vi.fn() }),
      cancel,
      merged: (body: { messages: number; imported_from?: string; imported_to?: string }) =>
        resolve({ respInfo: { status: 200 }, text: async () => JSON.stringify(body) }),
      refused: (status: number, reason: string) =>
        resolve({ respInfo: { status }, text: async () => reason }),
    };
  }

  async function reviewThenImport(picked: PickedFile[]) {
    await importIntoHistory(picked);

    const { phase, confirm } = useHistoryImportStore.getState();

    expect(phase).toBe("review");
    confirm?.();
  }

  beforeEach(() => {
    useHistoryImportStore.setState({ phase: "idle", review: [], confirm: null });
    useHistoryStore.setState({ refresh });
    refresh.mockClear();
    blobFetch.mockReset();
    fsSlice.mockReset();
    fsReadFile.mockReset();
    serveRecording(mcapTestFile());
    vi.spyOn(console, "error").mockImplementation(() => {});
    vi.spyOn(console, "warn").mockImplementation(() => {});
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  function reviewedMessages() {
    return useHistoryImportStore.getState().review[0]?.channels?.map((c) => [c.topic, c.messages]);
  }

  it("shows no message count when the file does not count messages per channel", async () => {
    const bytes = mcapTestFile({ counts: [] });

    await importIntoHistory([{ kind: "web", file: new File([bytes], "harbour.mcap") }]);

    expect(reviewedMessages()).toEqual([
      ["hydris/world", undefined],
      ["evidence/acoustic", undefined],
      ["hydris/stream/cam/video_frame", undefined],
    ]);
  });

  it("counts a channel the file's counts leave out as holding no messages", async () => {
    await importIntoHistory([{ kind: "web", file: new File([mcapTestFile()], "harbour.mcap") }]);

    expect(reviewedMessages()).toEqual([
      ["hydris/world", 4],
      ["evidence/acoustic", 3],
      ["hydris/stream/cam/video_frame", 0],
    ]);
  });

  it("leaves unchosen only the image annotations the node makes anew instead of importing", async () => {
    const bytes = mcapTestFile({
      channels: [
        {
          topic: "stream/cam-2/v/detections",
          schema: "foxglove.ImageAnnotations",
          metadata: { entity: "cam-2", annotates: "stream/cam-2/v" },
        },
        {
          topic: "stream/cam-2/v/boxes",
          schema: "foxglove.ImageAnnotations",
          encoding: "",
          metadata: { annotates: "stream/cam-2/v" },
        },
        {
          topic: "radar-4/detections",
          schema: "world.EntityChangeEvent",
          metadata: { entity: "radar-4" },
        },
        {
          topic: "stream/cam-3/v/detections",
          schema: "foxglove.ImageAnnotations",
          encoding: "json",
          metadata: { entity: "cam-3", annotates: "stream/cam-3/v" },
        },
        {
          topic: "operator/notes",
          schema: "google.protobuf.StringValue",
          metadata: { annotates: "stream/cam-2/v" },
        },
        {
          topic: "stream/cam-4/overlay",
          schema: "foxglove.ImageAnnotations",
          metadata: { entity: "cam-4" },
        },
      ],
    });

    await importIntoHistory([{ kind: "web", file: new File([bytes], "harbour.mcap") }]);

    expect(
      useHistoryImportStore.getState().review[0]?.channels?.map((c) => [c.topic, c.checked]),
    ).toEqual([
      ["stream/cam-2/v/detections", false],
      ["stream/cam-2/v/boxes", false],
      ["radar-4/detections", true],
      ["stream/cam-3/v/detections", true],
      ["operator/notes", true],
      ["stream/cam-4/overlay", true],
    ]);
  });

  it("says only that a refused file does not fit in what the budget leaves imports", async () => {
    const upload = historyUpload();

    blobFetch.mockReturnValueOnce(upload.task);
    await reviewThenImport([nativeRecording("ridge.mcap")]);

    upload.refused(
      413,
      "history: the file does not fit: 1.2 GB of room for imports (the budget less the local recording)\n",
    );

    await vi.waitFor(() => expect(useHistoryImportStore.getState().phase).toBe("error"));
    expect(useHistoryImportStore.getState().error).toBe(
      "Too large for the history: nothing of ridge.mcap was kept. An import must fit in the " +
        "storage budget less the local recording.",
    );
  });

  it("says why a summary could not be read, apart from a file without one", async () => {
    fsSlice.mockRejectedValue(new Error("Skipped 0 instead of the specified 2048 bytes"));

    await importIntoHistory([nativeRecording("ridge.mcap")]);

    expect(useHistoryImportStore.getState().review).toMatchObject([
      {
        name: "ridge.mcap",
        channels: null,
        unreadable: "Skipped 0 instead of the specified 2048 bytes",
      },
    ]);
  });

  it("shows on the timeline where the imported files landed, once the history knows them", async () => {
    const MINUTE = 60_000;
    const landedAt = Date.now() - 20 * 24 * 60 * MINUTE;
    const iso = (minutes: number) => new Date(landedAt + minutes * MINUTE).toISOString();
    const uploads = [historyUpload(), historyUpload()];

    for (const u of uploads) blobFetch.mockReturnValueOnce(u.task);

    refresh.mockImplementation(async () =>
      useHistoryStore.setState({ min: landedAt - 5 * MINUTE }),
    );

    await reviewThenImport(["ridge.mcap", "harbour.mcap"].map(nativeRecording));
    uploads[0]!.merged({ messages: 40, imported_from: iso(20), imported_to: iso(45) });
    await vi.waitFor(() => expect(blobFetch).toHaveBeenCalledTimes(2));
    uploads[1]!.merged({ messages: 9, imported_from: iso(0), imported_to: iso(30) });

    await vi.waitFor(() => expect(useHistoryImportStore.getState().phase).toBe("done"));
    await vi.waitFor(() =>
      expect(useHistoryStore.getState().range).toEqual({
        span: 45 * MINUTE,
        end: landedAt + 45 * MINUTE,
      }),
    );
  });

  it("keeps what the first files merged and refreshes the history when a later one fails", async () => {
    const uploads = [historyUpload(), historyUpload(), historyUpload()];

    for (const u of uploads) blobFetch.mockReturnValueOnce(u.task);

    await reviewThenImport(["a.mcap", "b.mcap", "c.mcap"].map(nativeRecording));
    uploads[0]!.merged({ messages: 1200 });
    await vi.waitFor(() => expect(blobFetch).toHaveBeenCalledTimes(2));
    uploads[1]!.merged({ messages: 45 });
    await vi.waitFor(() => expect(blobFetch).toHaveBeenCalledTimes(3));
    uploads[2]!.refused(500, "merge c.mcap: no space left on device\n");

    await vi.waitFor(() => expect(useHistoryImportStore.getState().phase).toBe("error"));
    expect(useHistoryImportStore.getState()).toMatchObject({
      error: "merge c.mcap: no space left on device",
      index: 2,
      count: 3,
      messages: 1245,
    });
    expect(refresh).toHaveBeenCalledOnce();
  });

  it("native: Cancel cancels the transfer and keeps what the files before it merged", async () => {
    const uploads = [historyUpload(), historyUpload()];

    for (const u of uploads) blobFetch.mockReturnValueOnce(u.task);

    await reviewThenImport(["a.mcap", "b.mcap"].map(nativeRecording));
    uploads[0]!.merged({ messages: 310 });
    await vi.waitFor(() => expect(blobFetch).toHaveBeenCalledTimes(2));
    useHistoryImportStore.getState().cancel?.();

    await vi.waitFor(() => expect(useHistoryImportStore.getState().phase).toBe("error"));
    expect(uploads[1]!.cancel).toHaveBeenCalledOnce();
    expect(useHistoryImportStore.getState()).toMatchObject({
      error: "Cancelled",
      index: 1,
      messages: 310,
    });
    expect(refresh).toHaveBeenCalledOnce();
  });
});
