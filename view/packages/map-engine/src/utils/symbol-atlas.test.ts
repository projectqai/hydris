import ms from "milsymbol";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { getSymbolAtlas } from "./symbol-atlas";

const ICON_SIZE = 32;

const AFFILIATIONS = ["F", "H", "N", "U", "A", "S"];
const DIMENSIONS = ["A", "G", "S", "U", "P", "F"];
const STATUSES = ["P", "A"];
const MODIFIERS = ["--", "A-"];

function frameMatrix(): string[] {
  const sidcs: string[] = [];
  for (const aff of AFFILIATIONS) {
    for (const dim of DIMENSIONS) {
      for (const status of STATUSES) {
        for (const mod of MODIFIERS) {
          sidcs.push(`S${aff}${dim}${status}------${mod}---`);
        }
      }
    }
  }
  return sidcs;
}

function installDomStub() {
  const ctx = { clearRect() {}, drawImage() {}, getImageData: () => ({ data: [] }) };
  vi.stubGlobal("document", { createElement: () => ({ getContext: () => ctx }) });
  vi.stubGlobal(
    "Image",
    class {
      onload: (() => void) | null = null;
      onerror: (() => void) | null = null;
      set src(_v: string) {}
    },
  );
}

describe("symbol atlas anchoring", () => {
  beforeEach(installDomStub);
  afterEach(() => vi.unstubAllGlobals());

  it("anchors every atlas symbol at milsymbol's true point", () => {
    const atlas = getSymbolAtlas(ICON_SIZE);
    const sidcs = frameMatrix();
    expect(sidcs.length).toBeGreaterThan(100);

    const keys = sidcs.map((sidc) => [sidc, atlas.getOrCreate(sidc, ICON_SIZE)] as const);
    for (const [sidc, key] of keys) {
      const entry = atlas.getEntry(key);
      expect(entry, sidc).toBeDefined();
      if (!entry) continue;
      const truth = new ms.Symbol(sidc, { size: ICON_SIZE }).getAnchor();
      expect(entry.anchorX).toBeCloseTo(truth.x, 5);
      expect(entry.anchorY).toBeCloseTo(truth.y, 5);
    }
  });

  it("does not fall back to the bbox center for off-center frames", () => {
    const atlas = getSymbolAtlas(ICON_SIZE);
    for (const sidc of ["SFAP-----------", "SFUP-----------", "SFGPUCI---A----"]) {
      const key = atlas.getOrCreate(sidc, ICON_SIZE);
      const e = atlas.getEntry(key);
      expect(e, sidc).toBeDefined();
      if (!e) continue;
      const offCenter =
        Math.abs(e.anchorX - e.width / 2) > 0.5 || Math.abs(e.anchorY - e.height / 2) > 0.5;
      expect(offCenter).toBe(true);
    }
  });
});

describe("symbol atlas overflow", () => {
  beforeEach(() => {
    installDomStub();
    vi.spyOn(console, "warn").mockImplementation(() => {});
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("keeps each symbol either in the atlas or as its own image, with its own size", async () => {
    vi.resetModules();
    const { getSymbolAtlas: freshAtlas } = await import("./symbol-atlas");
    const atlas = freshAtlas(ICON_SIZE);

    const sidcs = frameMatrix().flatMap((sidc) =>
      ["A", "B", "C", "D", "E", "F"].map(
        (echelon) => `${sidc.slice(0, 11)}${echelon}${sidc.slice(12)}`,
      ),
    );

    expect(new Set(sidcs).size).toBe(sidcs.length);
    const keys = sidcs.map((sidc) => [sidc, atlas.getOrCreate(sidc, ICON_SIZE)] as const);
    let placed = 0;
    let overflowed = 0;

    for (const [sidc, key] of keys) {
      const entry = atlas.getEntry(key);
      const overflow = atlas.getOverflowData(sidc, ICON_SIZE);
      const truth = new ms.Symbol(sidc, { size: ICON_SIZE }).getSize();
      const dims = entry ?? overflow;

      expect(!!entry !== !!overflow, sidc).toBe(true);
      expect(dims?.width, sidc).toBeCloseTo(truth.width, 5);
      expect(dims?.height, sidc).toBeCloseTo(truth.height, 5);

      if (entry) placed++;
      else overflowed++;
    }

    expect(placed).toBeGreaterThan(100);
    expect(overflowed).toBeGreaterThan(100);
    expect(atlas.getEntry(keys[0]![1])).toBeDefined();
  });
});
