import type { Position } from "./mgrs-grid";
import {
  MGRS_LABEL_FONT_WEIGHT,
  MGRS_LABEL_MONOSPACE_FONT_FAMILY,
  mgrsTextWidth,
} from "./mgrs-grid-font";

export type MgrsGridLabel = {
  zone: string;
  position: Position;
  text: string;
  prefix: string;
  suffix: string;
  pixelOffset: Position;
} & (
  | { placement: "zone" | "square" | "boundary" }
  | {
      placement: "left" | "bottom";
      axis: "easting" | "northing";
      value: number;
      precision: number;
      full: boolean;
      reference: string;
    }
);

export const MGRS_EDGE_LABEL_STYLE = {
  getSize: 12,
  fontFamily: MGRS_LABEL_MONOSPACE_FONT_FAMILY,
  fontWeight: MGRS_LABEL_FONT_WEIGHT,
  backgroundPadding: [4, 2] satisfies [number, number],
};

export const MGRS_ZONE_LABEL_SIZE = 18;
export const MGRS_EDGE_LABEL_OFFSET = 8;
export const MGRS_PLATE_ALPHA = 144;
export const LABEL_PADDING = [4, 2] as const;

export function mgrsLabelText(label: MgrsGridLabel): string {
  return `${label.prefix}${label.text}${label.suffix}`;
}

export function mgrsLabelMetrics(label: MgrsGridLabel) {
  const { getSize, backgroundPadding } = MGRS_EDGE_LABEL_STYLE;

  const size = label.placement === "zone" ? MGRS_ZONE_LABEL_SIZE : getSize;
  const width = mgrsTextWidth(mgrsLabelText(label), size);
  let [offsetX, offsetY] = label.pixelOffset;

  switch (label.placement) {
    case "left":
      offsetX += MGRS_EDGE_LABEL_OFFSET + width / 2;
      break;
    case "bottom":
      offsetY -= MGRS_EDGE_LABEL_OFFSET + size / 2;
      break;
    case "zone":
    case "square":
    case "boundary":
      break;
  }

  return {
    halfWidth: width / 2 + backgroundPadding[0],
    halfHeight: (size * label.text.split("\n").length) / 2 + backgroundPadding[1],
    offsetX,
    offsetY,
  };
}
