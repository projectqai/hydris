import { describe, expect, it } from "vitest";

import { canEmbedFullscreen, toEmbedUrl } from "./embed-providers";

describe("embed providers", () => {
  it("turns video pages into their embed URLs", () => {
    expect(toEmbedUrl("https://www.youtube.com/live/aB1yRz0HhdY?si=x")).toBe(
      "https://www.youtube.com/embed/aB1yRz0HhdY",
    );
    expect(toEmbedUrl("https://www.youtube.com/watch?v=abc&t=3")).toBe(
      "https://www.youtube.com/embed/abc",
    );
    expect(toEmbedUrl("https://youtu.be/xyz")).toBe("https://www.youtube.com/embed/xyz");
    expect(toEmbedUrl("https://vimeo.com/42")).toBe("https://player.vimeo.com/video/42");
  });

  it("leaves other pages as they are", () => {
    expect(toEmbedUrl("https://example.com/cam")).toBe("https://example.com/cam");
  });

  it("allows fullscreen for known providers and our own pages only", () => {
    expect(canEmbedFullscreen("https://youtu.be/xyz", "https://node.local")).toBe(true);
    expect(canEmbedFullscreen("/plugin/x", "https://node.local")).toBe(true);
    expect(canEmbedFullscreen("https://example.com/cam", "https://node.local")).toBe(false);
  });
});
