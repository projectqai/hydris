import type { BaseLayer, RGBA } from "../types";

export type ColorTheme = {
  fill: RGBA;
  line: RGBA;
  lineUnresolved: RGBA;
  lineCasing: RGBA;
  vertex: RGBA;
  vertexUnresolved: RGBA;
  label: RGBA;
  labelUnresolved: RGBA;
  labelBackground: RGBA;
  labelOutline: RGBA;
};

export const THEMES: Record<BaseLayer, ColorTheme> = {
  satellite: {
    fill: [255, 255, 255, 88],
    line: [255, 255, 255, 255],
    lineUnresolved: [255, 255, 255, 80],
    lineCasing: [16, 16, 16, 220],
    vertex: [80, 220, 60, 255],
    vertexUnresolved: [80, 220, 60, 110],
    label: [255, 255, 255, 240],
    labelUnresolved: [255, 255, 255, 120],
    labelBackground: [16, 16, 16, 255],
    labelOutline: [0, 0, 0, 200],
  },
  dark: {
    fill: [80, 140, 255, 46],
    line: [80, 140, 255, 255],
    lineUnresolved: [80, 140, 255, 80],
    lineCasing: [16, 20, 28, 220],
    vertex: [80, 220, 60, 255],
    vertexUnresolved: [80, 220, 60, 110],
    label: [80, 140, 255, 240],
    labelUnresolved: [80, 140, 255, 120],
    labelBackground: [16, 20, 28, 255],
    labelOutline: [0, 0, 0, 200],
  },
  street: {
    fill: [40, 70, 180, 38],
    line: [40, 70, 180, 255],
    lineUnresolved: [40, 70, 180, 80],
    lineCasing: [245, 245, 245, 220],
    vertex: [80, 220, 60, 255],
    vertexUnresolved: [80, 220, 60, 110],
    label: [40, 70, 180, 240],
    labelUnresolved: [40, 70, 180, 120],
    labelBackground: [245, 245, 245, 255],
    labelOutline: [255, 255, 255, 180],
  },
};
