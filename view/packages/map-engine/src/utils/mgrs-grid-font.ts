export const MGRS_LABEL_MONOSPACE_FONT_FAMILY =
  "ui-monospace, SFMono-Regular, Menlo, Consolas, monospace";

export const MGRS_LABEL_FONT_WEIGHT = 600;
export const MGRS_LABEL_CHARACTERS = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ ";

const TYPICAL_MONOSPACE_ADVANCE_EM = 0.6;

let advancesEm: Map<string, number> | undefined;

function measureAdvancesEm(): Map<string, number> {
  // Node has no canvas.
  const context = globalThis.document?.createElement("canvas").getContext("2d");

  if (context) {
    context.font = `${MGRS_LABEL_FONT_WEIGHT} 100px ${MGRS_LABEL_MONOSPACE_FONT_FAMILY}`;
  }

  return new Map(
    [...MGRS_LABEL_CHARACTERS].map((char) => [
      char,
      context ? context.measureText(char).width / 100 : TYPICAL_MONOSPACE_ADVANCE_EM,
    ]),
  );
}

function advanceEm(char: string): number {
  advancesEm ??= measureAdvancesEm();
  const advance = advancesEm.get(char);

  if (advance === undefined) throw new Error(`No grid label width for ${JSON.stringify(char)}`);

  return advance;
}

export function mgrsTextWidth(text: string, size: number): number {
  const lineWidths = text
    .split("\n")
    .map((line) => [...line].reduce((width, char) => width + advanceEm(char), 0));

  return Math.max(...lineWidths) * size;
}
