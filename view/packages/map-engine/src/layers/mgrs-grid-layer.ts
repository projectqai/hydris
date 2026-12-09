import { CompositeLayer, type UpdateParameters } from "@deck.gl/core";
import { ClipExtension, type ClipExtensionProps } from "@deck.gl/extensions";
import { PathLayer } from "@deck.gl/layers";

import type { BaseLayer } from "../types";
import {
  type GridLine,
  type MgrsGridGeometry,
  type ViewportBounds,
  worldCopyOffset,
} from "../utils/mgrs-grid";
import { THEMES } from "./path-theme";

const clipExtension = new ClipExtension();
const LINE_WIDTH = 1.5;
const CASING_WIDTH = 2.5;
const WORLD_WIDTH_SCALE = 1 / 3;
const MIN_STANDARD_SPACING_PX = (1_000 / 100_000 / 0.0254) * 96;

export class MgrsGridLayer extends CompositeLayer<{
  geometry: MgrsGridGeometry;
  bounds: ViewportBounds;
  baseLayer?: BaseLayer;
}> {
  static override layerName = "MgrsGridLayer";

  override shouldUpdateState({ changeFlags }: UpdateParameters<this>): boolean {
    return changeFlags.somethingChanged;
  }

  renderLayers() {
    const { geometry, bounds, baseLayer } = this.props;
    const [west, , east] = this.context.viewport.getBounds();
    // Keep path extrusion near the wrapped camera origin so float32 retains pixel-sized widths.
    const offset = worldCopyOffset(bounds, { west, east });

    const widthScale =
      WORLD_WIDTH_SCALE +
      (1 - WORLD_WIDTH_SCALE) * Math.max(0, Math.min(1, this.context.viewport.zoom - 2));

    return createMgrsGridLayers({
      data: geometry,
      baseLayer,
      widthScale,
      metersPerPixel: this.context.viewport.metersPerPixel,
    }).map(
      (layer) =>
        // SAFETY: deck.gl types clone as any, and it returns a layer of the same class
        layer.clone(
          this.getSubLayerProps({
            id: layer.id,
            extensions: layer.props.extensions,
            modelMatrix: [1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0, offset, 0, 0, 1],
          }),
        ) as typeof layer,
    );
  }
}

export function createMgrsGridLayers({
  data,
  baseLayer = "satellite",
  widthScale = 1,
  metersPerPixel,
}: {
  data: MgrsGridGeometry;
  baseLayer?: BaseLayer;
  widthScale?: number;
  metersPerPixel?: number;
}) {
  const theme = THEMES[baseLayer];

  return (["casing", "line"] as const).flatMap((stroke) => {
    const [red, green, blue] = stroke === "casing" ? theme.lineCasing : theme.line;
    const width = (stroke === "casing" ? LINE_WIDTH + CASING_WIDTH : LINE_WIDTH) * widthScale;

    const style = {
      getPath: (path: [number, number][]) => path,
      getColor: [red, green, blue, 160],
      widthUnits: "pixels",
      getWidth: width,
      widthMinPixels: width,
      pickable: false,
    } as const;

    return [
      new PathLayer<[number, number][]>({
        id: `mgrs-grid-zones:${stroke}`,
        data: data.zoneLines,
        ...style,
      }),
      ...data.cells.map((cell) => {
        const spacing = metersPerPixel === undefined ? Infinity : cell.precision / metersPerPixel;
        const cellWidth = width * Math.min(1, spacing / MIN_STANDARD_SPACING_PX);

        return new PathLayer<GridLine, ClipExtensionProps>({
          id: `mgrs-grid-cells:${cell.id}:${stroke}`,
          data: cell.lines,
          ...style,
          getPath: (line) => line.path,
          getWidth: cellWidth,
          widthMinPixels: cellWidth,
          extensions: [clipExtension],
          clipBounds: cell.bounds,
          clipByInstance: false,
        });
      }),
    ];
  });
}
