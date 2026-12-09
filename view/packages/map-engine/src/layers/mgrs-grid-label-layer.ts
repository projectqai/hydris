import { CompositeLayer, type UpdateParameters } from "@deck.gl/core";
import { TextLayer } from "@deck.gl/layers";

import type { BaseLayer, MapInset } from "../types";
import { type MgrsGridGeometry, type ViewportBounds, worldCopyOffset } from "../utils/mgrs-grid";
import { MGRS_LABEL_CHARACTERS } from "../utils/mgrs-grid-font";
import {
  MGRS_EDGE_LABEL_OFFSET,
  MGRS_EDGE_LABEL_STYLE,
  MGRS_PLATE_ALPHA,
  MGRS_ZONE_LABEL_SIZE,
  type MgrsGridLabel,
  mgrsLabelText,
} from "../utils/mgrs-grid-label-style";
import { buildMgrsGridLabels } from "../utils/mgrs-grid-labels";
import { THEMES } from "./path-theme";

export const MGRS_LABEL_ANCHORS: Record<
  MgrsGridLabel["placement"],
  {
    size: number;
    pixelOffset: [number, number];
    textAnchor: "start" | "middle";
    alignmentBaseline: "center" | "bottom";
  }
> = {
  zone: {
    size: MGRS_ZONE_LABEL_SIZE,
    pixelOffset: [0, 0],
    textAnchor: "middle",
    alignmentBaseline: "center",
  },
  left: {
    size: MGRS_EDGE_LABEL_STYLE.getSize,
    pixelOffset: [MGRS_EDGE_LABEL_OFFSET, 0],
    textAnchor: "start",
    alignmentBaseline: "center",
  },
  bottom: {
    size: MGRS_EDGE_LABEL_STYLE.getSize,
    pixelOffset: [0, -MGRS_EDGE_LABEL_OFFSET],
    textAnchor: "middle",
    alignmentBaseline: "bottom",
  },
  square: {
    size: MGRS_EDGE_LABEL_STYLE.getSize,
    pixelOffset: [0, 0],
    textAnchor: "middle",
    alignmentBaseline: "center",
  },
  boundary: {
    size: MGRS_EDGE_LABEL_STYLE.getSize,
    pixelOffset: [0, 0],
    textAnchor: "middle",
    alignmentBaseline: "center",
  },
};

export function createMgrsGridLabelLayers({
  data,
  baseLayer = "satellite",
}: {
  data: MgrsGridLabel[];
  baseLayer?: BaseLayer;
}) {
  const theme = THEMES[baseLayer];

  return Object.entries(MGRS_LABEL_ANCHORS).map(([placement, anchor]) => {
    const { size, pixelOffset, textAnchor, alignmentBaseline } = anchor;

    return new TextLayer<MgrsGridLabel>({
      id: `mgrs-grid-labels:${placement}`,
      data: data.filter((label) => label.placement === placement),
      getPosition: (label) => label.position,
      getText: mgrsLabelText,
      ...MGRS_EDGE_LABEL_STYLE,
      getSize: size,
      getColor: theme.label,
      getTextAnchor: textAnchor,
      getAlignmentBaseline: alignmentBaseline,
      getPixelOffset: (label) => [
        label.pixelOffset[0] + pixelOffset[0],
        label.pixelOffset[1] + pixelOffset[1],
      ],
      characterSet: MGRS_LABEL_CHARACTERS,
      background: true,
      getBackgroundColor: [
        theme.labelBackground[0],
        theme.labelBackground[1],
        theme.labelBackground[2],
        MGRS_PLATE_ALPHA,
      ],
      backgroundBorderRadius: 4,
      pickable: false,
    });
  });
}

export class MgrsGridLabelLayer extends CompositeLayer<{
  geometry: MgrsGridGeometry;
  bounds: ViewportBounds;
  mapInsets?: MapInset[];
  baseLayer?: BaseLayer;
}> {
  static override layerName = "MgrsGridLabelLayer";

  override shouldUpdateState({ changeFlags }: UpdateParameters<this>): boolean {
    return changeFlags.somethingChanged;
  }

  renderLayers() {
    const { viewport } = this.context;
    const { geometry, bounds, baseLayer, mapInsets } = this.props;
    const [west, south, east, north] = viewport.getBounds();
    const offset = worldCopyOffset({ west, east }, bounds);

    const labels = buildMgrsGridLabels(
      geometry,
      { west: west + offset, south, east: east + offset, north },
      {
        width: viewport.width,
        height: viewport.height,
        project: (position) => viewport.project([position[0] - offset, position[1]]),
        unproject: (position) => {
          const [lng, lat] = viewport.unproject(position);

          return [lng! + offset, lat!];
        },
        insets: mapInsets ?? [],
      },
    );

    for (const label of labels) label.position = [label.position[0] - offset, label.position[1]];

    return createMgrsGridLabelLayers({ data: labels, baseLayer }).map(
      (layer) =>
        // SAFETY: deck.gl types clone as any, and it returns a layer of the same class
        layer.clone(this.getSubLayerProps({ id: layer.id })) as typeof layer,
    );
  }
}
