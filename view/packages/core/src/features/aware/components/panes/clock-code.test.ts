import { describe, expect, it } from "vitest";

import { CODE_BITS, CODE_STEP_MS, codeCells } from "./clock-code";

const decode = (cells: boolean[]) => {
  let gray = 0;
  for (const b of cells.slice(1, -1)) gray = (gray << 1) | (b ? 1 : 0);
  let n = gray;
  for (let s = gray >> 1; s; s >>= 1) n ^= s;
  return n;
};

describe("codeCells", () => {
  it("has black guards around the bits, and decodes to the step", () => {
    const t = 1795366800000 + 12_345;
    const cells = codeCells(t);
    expect(cells).toHaveLength(CODE_BITS + 2);
    expect(cells[0] && cells[cells.length - 1]).toBe(true);
    expect(decode(cells)).toBe(Math.floor(t / CODE_STEP_MS) % 2 ** CODE_BITS);
  });

  it("changes one cell per step, across the wrap too", () => {
    const t0 = Math.floor(1795366800000 / CODE_STEP_MS) * CODE_STEP_MS + 1;
    for (let i = 0; i < 2 ** CODE_BITS + 3; i++) {
      const a = codeCells(t0 + i * CODE_STEP_MS);
      const b = codeCells(t0 + (i + 1) * CODE_STEP_MS);
      expect(a.filter((x, j) => x !== b[j])).toHaveLength(1);
    }
  });
});
