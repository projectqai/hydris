import type { LabelBox } from "./label-box";
import { mgrsTextWidth } from "./mgrs-grid-font";

export type DrawnLabelStyle = {
  size: number;
  padding: readonly [number, number];
  textAnchor: "start" | "middle" | "end";
  alignmentBaseline: "top" | "center" | "bottom";
  pixelOffset: readonly [number, number];
};

export function drawnLabelBox(
  text: string,
  style: DrawnLabelStyle,
  screen: readonly [number, number],
): LabelBox {
  const { size, padding, textAnchor, alignmentBaseline } = style;
  const width = mgrsTextWidth(text, size);
  const height = size * text.split("\n").length;

  // The anchor positions the text. The background plate grows outward from it by the padding,
  // so the padding is not part of the anchored extent.
  const anchorShift = textAnchor === "start" ? width / 2 : textAnchor === "end" ? -width / 2 : 0;

  const baselineShift =
    alignmentBaseline === "top" ? height / 2 : alignmentBaseline === "bottom" ? -height / 2 : 0;

  return {
    x: screen[0] + style.pixelOffset[0] + anchorShift,
    y: screen[1] + style.pixelOffset[1] + baselineShift,
    halfWidth: width / 2 + padding[0],
    halfHeight: height / 2 + padding[1],
  };
}
