import { describe, expect, it, vi } from "vitest";

vi.mock("../../../lib/api/world-client", () => ({ baseUrl: "" }));
vi.mock("../../../lib/download", () => ({ DownloadDismissed: class {}, streamDownload: vi.fn() }));

vi.mock("@hydris/ui/lib/sonner", () => ({ toast: { error: vi.fn(), info: vi.fn() } }));

import { exportQuery } from "./history-export-store";

describe("exportQuery", () => {
  it("leaves the node's defaults to apply, and asks for what is on", () => {
    expect(exportQuery({ foxglove: false, internal: false }).toString()).toBe("");
    expect(exportQuery({ foxglove: true, internal: true }).toString()).toBe(
      "foxglove=1&internal=1",
    );
  });
});
