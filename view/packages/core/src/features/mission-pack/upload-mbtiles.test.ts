import { create } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import {
  EntityChangeResponseSchema,
  EntitySchema,
  ExpireEntityResponseSchema,
  GetEntityResponseSchema,
} from "@projectqai/proto/world";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("../../lib/api/world-client", () => ({
  baseUrl: "http://localhost:50051",
  worldClient: {
    push: vi.fn(),
    getEntity: vi.fn(),
    expireEntity: vi.fn(),
  },
}));

const nativeFetch = vi.hoisted(() => vi.fn());

vi.mock("react-native-blob-util", () => ({
  default: {
    fetch: nativeFetch,
    wrap: (uri: string) => `wrapped:${uri}`,
  },
}));

vi.mock("@hydris/ui/lib/sonner", () => ({
  toast: {
    loading: vi.fn(),
    success: vi.fn(),
    error: vi.fn(),
    info: vi.fn(),
    dismiss: vi.fn(),
  },
}));

import { toast } from "@hydris/ui/lib/sonner";
import ReactNativeBlobUtil from "react-native-blob-util";

import { worldClient } from "../../lib/api/world-client";
import type { PickedFile } from "../../lib/use-file-picker";
import { uploadMbtiles } from "./upload-mbtiles";

function deferred<T>() {
  let resolve!: (value: T) => void;
  let reject!: (reason: Error) => void;

  const promise = new Promise<T>((yes, no) => {
    resolve = yes;
    reject = no;
  });

  return { promise, resolve, reject };
}

function nativeUpload() {
  const pending = deferred<{ respInfo: { status: number }; text: () => string }>();

  const task = Object.assign(pending.promise, {
    cancel: vi.fn(() => pending.reject(new Error("canceled"))),
    uploadProgress: vi.fn(),
  });

  nativeFetch.mockImplementation(() => task);

  return {
    task,
    finish: (status = 204, text = "") => {
      pending.resolve({ respInfo: { status }, text: () => text });
    },
    fail: pending.reject,
  };
}

const picked: PickedFile = {
  kind: "native",
  uri: "content://downloads/germany.mbtiles",
  name: "Germany.mbtiles",
  size: 3_000_000_000,
};

function readyMap(sizeBytes = 3_000_000_000n) {
  return create(EntitySchema, {
    id: "imported-map",
    artifact: { sizeBytes, sha256: "verified-hash" },
    mapLayer: { source: { case: "tiles", value: { url: "/tiles/imported-map/{z}/{x}/{y}.png" } } },
  });
}

function cancelImport() {
  const action = vi.mocked(toast.loading).mock.calls[0]?.[1]?.action;

  if (!action || typeof action !== "object" || !("onClick" in action)) {
    throw new Error("Import did not provide a Cancel action");
  }

  action.onClick();
}

beforeEach(() => {
  vi.clearAllMocks();
  vi.mocked(worldClient.push).mockResolvedValue(
    create(EntityChangeResponseSchema, { accepted: true }),
  );
  vi.mocked(worldClient.getEntity).mockResolvedValue(
    create(GetEntityResponseSchema, { entity: readyMap() }),
  );
  vi.mocked(worldClient.expireEntity).mockResolvedValue(
    create(ExpireEntityResponseSchema, { expired: 1 }),
  );
  vi.spyOn(console, "error").mockImplementation(() => {});
});

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("offline map imports", () => {
  it("waits for map readiness before declaring success", async () => {
    const upload = nativeUpload();
    const readiness = deferred<Awaited<ReturnType<typeof worldClient.getEntity>>>();
    vi.mocked(worldClient.getEntity).mockReturnValue(readiness.promise);
    const result = uploadMbtiles(picked);

    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledOnce());
    upload.finish();
    await vi.waitFor(() => expect(worldClient.getEntity).toHaveBeenCalledOnce());
    expect(toast.success).not.toHaveBeenCalled();

    readiness.resolve(create(GetEntityResponseSchema, { entity: readyMap() }));
    await result;

    expect(toast.success).toHaveBeenCalledOnce();
    expect(worldClient.expireEntity).not.toHaveBeenCalled();
  });

  it("shows the engine's error and removes the import entity", async () => {
    const upload = nativeUpload();
    const result = uploadMbtiles(picked);

    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledOnce());
    upload.finish(507, "store artifact: internal disk path: no space left");
    await result;

    expect(toast.error).toHaveBeenCalledWith(
      "Could not import Germany",
      expect.objectContaining({
        description: "store artifact: internal disk path: no space left",
      }),
    );
    const id = vi.mocked(worldClient.push).mock.calls[0]![0].changes![0]!.id;
    expect(worldClient.expireEntity).toHaveBeenCalledWith({ id }, expect.anything());
    expect(worldClient.getEntity).not.toHaveBeenCalled();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("explains an engine rejection that carries no message", async () => {
    const upload = nativeUpload();
    vi.mocked(worldClient.getEntity).mockRejectedValue(new ConnectError("", Code.Internal));
    const result = uploadMbtiles(picked);
    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledOnce());
    upload.finish();
    await result;

    expect(toast.error).toHaveBeenCalledWith(
      "Could not import Germany",
      expect.objectContaining({
        description: expect.stringMatching(/valid MBTiles/i),
      }),
    );
  });

  it("cancels during entity creation without starting an upload or leaving the entity behind", async () => {
    nativeUpload();
    const creation = deferred<Awaited<ReturnType<typeof worldClient.push>>>();
    vi.mocked(worldClient.push).mockReturnValue(creation.promise);
    const result = uploadMbtiles(picked);

    cancelImport();
    creation.resolve(create(EntityChangeResponseSchema, { accepted: true }));
    await result;

    expect(ReactNativeBlobUtil.fetch).not.toHaveBeenCalled();
    expect(worldClient.expireEntity).toHaveBeenCalledOnce();
    expect(toast.info).toHaveBeenCalledWith("Import cancelled", expect.anything());
    expect(toast.error).not.toHaveBeenCalled();
  });

  it("cancels an active native transfer and removes the entity", async () => {
    const upload = nativeUpload();
    const result = uploadMbtiles(picked);
    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledOnce());

    cancelImport();
    await result;

    expect(upload.task.cancel).toHaveBeenCalledOnce();
    expect(toast.info).toHaveBeenCalledWith("Import cancelled", expect.anything());
    expect(worldClient.expireEntity).toHaveBeenCalledOnce();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("aborts web transfers from the same Cancel action", async () => {
    const fetch = vi.fn(
      (_url: string, options: globalThis.RequestInit) =>
        new Promise<Response>((_resolve, reject) => {
          options.signal?.addEventListener("abort", () =>
            reject(new DOMException("Aborted", "AbortError")),
          );
        }),
    );

    vi.stubGlobal("fetch", fetch);
    const result = uploadMbtiles({ kind: "web", file: new File(["test map"], "Web.mbtiles") });
    await vi.waitFor(() => expect(fetch).toHaveBeenCalledOnce());

    cancelImport();
    await result;

    expect(toast.info).toHaveBeenCalledWith("Import cancelled", expect.anything());
    expect(worldClient.expireEntity).toHaveBeenCalledOnce();
    expect(toast.success).not.toHaveBeenCalled();
  });

  it("does not turn a failed upload into a cancellation while cleanup is pending", async () => {
    const upload = nativeUpload();
    const cleanup = deferred<Awaited<ReturnType<typeof worldClient.expireEntity>>>();
    vi.mocked(worldClient.expireEntity).mockReturnValue(cleanup.promise);
    const result = uploadMbtiles(picked);
    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledOnce());
    upload.finish(507);
    await vi.waitFor(() => expect(worldClient.expireEntity).toHaveBeenCalledOnce());

    cancelImport();
    cleanup.resolve(create(ExpireEntityResponseSchema, { expired: 1 }));
    await result;

    expect(toast.info).not.toHaveBeenCalled();
    expect(toast.error).toHaveBeenCalledWith(
      "Could not import Germany",
      expect.objectContaining({
        description: "HTTP 507",
      }),
    );
  });

  it("rejects a successful upload that has no map layer", async () => {
    const upload = nativeUpload();
    const entity = readyMap();
    entity.mapLayer = undefined;
    vi.mocked(worldClient.getEntity).mockResolvedValue(create(GetEntityResponseSchema, { entity }));
    const result = uploadMbtiles(picked);
    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledOnce());
    upload.finish();
    await result;

    expect(toast.error).toHaveBeenCalledWith(
      "Could not import Germany",
      expect.objectContaining({
        description: expect.stringMatching(/valid MBTiles/i),
      }),
    );
    expect(toast.success).not.toHaveBeenCalled();
    expect(worldClient.expireEntity).toHaveBeenCalledOnce();
  });

  it("rejects truncated uploads even when a map layer exists", async () => {
    const upload = nativeUpload();
    vi.mocked(worldClient.getEntity).mockResolvedValue(
      create(GetEntityResponseSchema, {
        entity: readyMap(8192n),
      }),
    );
    const result = uploadMbtiles(picked);
    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledOnce());
    upload.finish();
    await result;

    expect(toast.error).toHaveBeenCalledWith(
      "Could not import Germany",
      expect.objectContaining({
        description: expect.stringMatching(/incomplete/i),
      }),
    );
    expect(toast.success).not.toHaveBeenCalled();
    expect(worldClient.expireEntity).toHaveBeenCalledOnce();
  });

  it("reports cleanup failures without exposing transport exceptions", async () => {
    const upload = nativeUpload();
    vi.mocked(worldClient.expireEntity).mockRejectedValue(
      new ConnectError("offline", Code.Unavailable),
    );
    const result = uploadMbtiles(picked);
    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledOnce());
    upload.fail(new Error("java.net.ProtocolException: expected 0 bytes but received 10240"));
    await result;

    expect(toast.error).toHaveBeenCalledWith(
      "Could not import Germany",
      expect.objectContaining({
        description: expect.stringMatching(/cleaning up/i),
      }),
    );
    expect(JSON.stringify(vi.mocked(toast.error).mock.calls)).not.toContain("ProtocolException");
  });

  it("rejects empty files before creating an entity", async () => {
    await uploadMbtiles({ ...picked, size: 0 });

    expect(toast.error).toHaveBeenCalledWith(
      "Could not import Germany",
      expect.objectContaining({
        description: expect.stringMatching(/empty/i),
      }),
    );
    expect(worldClient.push).not.toHaveBeenCalled();
    expect(worldClient.expireEntity).not.toHaveBeenCalled();
  });

  it("keeps concurrent imports separate even when they start in the same millisecond", async () => {
    vi.spyOn(Date, "now").mockReturnValue(1793535741704);
    const first = nativeUpload();
    const firstResult = uploadMbtiles(picked);
    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledTimes(1));
    const second = nativeUpload();
    const secondResult = uploadMbtiles({ ...picked, name: "Other.mbtiles" });
    await vi.waitFor(() => expect(ReactNativeBlobUtil.fetch).toHaveBeenCalledTimes(2));

    const ids = vi.mocked(worldClient.push).mock.calls.map(([request]) => request.changes![0]!.id);
    expect(new Set(ids).size).toBe(2);
    first.finish();
    second.finish();
    await Promise.all([firstResult, secondResult]);
  });
});
