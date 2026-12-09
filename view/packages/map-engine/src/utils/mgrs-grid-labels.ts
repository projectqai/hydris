import { GridType } from "@ngageoint/mgrs-js";

import { boxesOverlap, type LabelBox } from "./label-box";
import {
  type MgrsGridGeometry,
  type MgrsGridZone,
  snapToMetricLine,
  squareReference,
  type ViewportBounds,
} from "./mgrs-grid";
import { buildGridLabelCandidates, type GridLabelCandidate } from "./mgrs-grid-label-candidates";
import {
  fitSquareIdentifier,
  type GridLabelLayout,
  type GridLabelViewport,
  type ScreenBounds,
} from "./mgrs-grid-label-fitting";
import { type MgrsGridLabel, mgrsLabelMetrics, mgrsLabelText } from "./mgrs-grid-label-style";
import { LABEL_ROUNDOFF_PX } from "./mgrs-grid-placement";

const CORNERS = {
  single: [
    { axis: "easting", horizontal: "left", vertical: "bottom" },
    { axis: "northing", horizontal: "left", vertical: "bottom" },
  ],
  junction: [
    { axis: "easting", horizontal: "left", vertical: "bottom" },
    { axis: "northing", horizontal: "left", vertical: "bottom" },
    { axis: "northing", horizontal: "left", vertical: "top" },
    { axis: "easting", horizontal: "right", vertical: "bottom" },
  ],
} as const;

function cornerCandidates(
  candidates: GridLabelCandidate[],
  zoneCount: number,
  project: GridLabelLayout["project"],
): GridLabelCandidate[][] {
  if (zoneCount === 0) return [];

  const screen = new Map(
    candidates.flatMap((candidate) =>
      "axis" in candidate.label ? [[candidate, project(candidate.label.position)] as const] : [],
    ),
  );

  return CORNERS[zoneCount > 1 ? "junction" : "single"].map(({ axis, horizontal, vertical }) =>
    candidates
      .filter(({ label }) => "axis" in label && label.axis === axis)
      .sort((a, b) => {
        const [ax, ay] = screen.get(a)!;
        const [bx, by] = screen.get(b)!;
        const horizontalOrder = horizontal === "left" ? ax! - bx! : bx! - ax!;
        const verticalOrder = vertical === "top" ? ay! - by! : by! - ay!;

        if (axis === "easting") return horizontalOrder || verticalOrder;

        return verticalOrder || horizontalOrder;
      }),
  );
}

function withFullReference(candidate: GridLabelCandidate, layout: GridLabelViewport) {
  const { label } = candidate;

  if (!("axis" in label)) return candidate;

  const fullLabel = { ...label, full: true };

  // The digits are the value inside the 100 km square, as in an MGRS reference, never the UTM
  // value: "32U NV 402400" would parse as a different point.
  if (label.precision === GridType.HUNDRED_KILOMETER) {
    fullLabel.prefix = `${label.zone} `;
  } else {
    fullLabel.prefix = `${label.reference} `;
    fullLabel.suffix = "0".repeat(Math.log10(label.precision));
  }

  // A left-edge value grows to the right, so its plate keeps the gap it had to the edge.
  if (label.placement === "left" && candidate.line) {
    const growth = mgrsLabelMetrics(fullLabel).halfWidth - mgrsLabelMetrics(label).halfWidth;
    const [x, y] = layout.project(label.position);
    const [lng, lat] = layout.unproject([x! + growth, y!]);
    fullLabel.position = snapToMetricLine(candidate.line, [lng!, lat!]);
  }

  return { ...candidate, label: fullLabel };
}

function centreOnAnchor(label: MgrsGridLabel): MgrsGridLabel {
  if (!("axis" in label)) return label;

  const { offsetX, offsetY } = mgrsLabelMetrics({ ...label, pixelOffset: [0, 0] });

  return { ...label, pixelOffset: [-offsetX, -offsetY] };
}

function layoutGridLabels(
  candidates: GridLabelCandidate[],
  corners: GridLabelCandidate[][],
  layout: GridLabelViewport,
  insets: LabelBox[],
): MgrsGridLabel[] {
  const labels: MgrsGridLabel[] = [];
  const plates = [...insets];
  const identifiedSquares = new Set<string>();
  const namedZones = new Set<MgrsGridZone>();
  const linedZones = new Set(candidates.flatMap(({ line }) => (line ? [line.zone] : [])));

  const identifierOf = (label: MgrsGridLabel) =>
    label.placement === "square" || label.placement === "boundary"
      ? label.text.replace("\n", " ")
      : null;

  const plateInsideZone = ({ zone }: GridLabelCandidate, label: MgrsGridLabel): LabelBox | null => {
    const metrics = mgrsLabelMetrics(label);
    const [x, y] = layout.project(label.position);
    const region = layout.zoneBounds(zone);

    const plate = {
      x: x! + metrics.offsetX,
      y: y! + metrics.offsetY,
      halfWidth: metrics.halfWidth,
      halfHeight: metrics.halfHeight,
    };

    if (
      plate.x - plate.halfWidth < Math.max(0, region.left) - LABEL_ROUNDOFF_PX ||
      plate.x + plate.halfWidth > Math.min(layout.width, region.right) + LABEL_ROUNDOFF_PX ||
      plate.y - plate.halfHeight < Math.max(0, region.top) - LABEL_ROUNDOFF_PX ||
      plate.y + plate.halfHeight > Math.min(layout.height, region.bottom) + LABEL_ROUNDOFF_PX
    )
      return null;

    return plate;
  };

  const place = (candidate: GridLabelCandidate): boolean => {
    const label = centreOnAnchor({ ...candidate.label });
    const identifier = identifierOf(label);

    if (identifier !== null && identifiedSquares.has(identifier)) return false;

    const plate = plateInsideZone(candidate, label);

    if (!plate || plates.some((other) => boxesOverlap(plate, other))) return false;
    plates.push(plate);
    labels.push(label);

    if (identifier !== null) {
      identifiedSquares.add(identifier);
      namedZones.add(candidate.zone);
    } else if ("full" in label && label.full && mgrsLabelText(label).includes(label.reference)) {
      identifiedSquares.add(label.reference);
    }

    return true;
  };

  const namesGround = ({ label, zone }: GridLabelCandidate) => {
    const [x, y] = layout.project(label.position);
    const [lng, lat] = layout.unproject([x! + label.pixelOffset[0], y! + label.pixelOffset[1]]);

    return squareReference(zone, [lng!, lat!], [0, 0]) === label.text.replace("\n", " ");
  };

  const designated = new Set<GridLabelCandidate>();

  for (const group of corners) {
    for (const candidate of group) {
      if (!place(withFullReference(candidate, layout))) continue;

      designated.add(candidate);
      break;
    }
  }

  for (const source of candidates) {
    if ("axis" in source.label || source.label.placement === "boundary") continue;
    const separators = source.label.text.includes(" ") ? [" ", "\n"] : [" "];

    for (const separator of separators) {
      const candidate = fitSquareIdentifier(source, separator, layout);

      if (candidate && place(candidate)) break;
    }
  }

  for (const candidate of candidates) {
    const { label } = candidate;

    if (!("axis" in label) || label.precision === GridType.HUNDRED_KILOMETER) continue;

    if (!designated.has(candidate)) place(candidate);
  }

  for (const source of candidates) {
    if (source.label.placement !== "boundary") continue;

    if (namedZones.has(source.zone) || !linedZones.has(source.zone)) continue;

    if (namesGround(source)) place(source);
  }

  return labels;
}

export function buildMgrsGridLabels(
  geometry: MgrsGridGeometry,
  bounds: ViewportBounds,
  layout: GridLabelLayout,
): MgrsGridLabel[] {
  const { insets, ...camera } = layout;
  const zoneBounds = new Map<MgrsGridZone, ScreenBounds>();

  const viewport: GridLabelViewport = {
    ...camera,
    zoneBounds: (zone) => {
      let region = zoneBounds.get(zone);

      if (!region) {
        const southwest = camera.project([zone.bounds[0], zone.bounds[1]]);
        const northeast = camera.project([zone.bounds[2], zone.bounds[3]]);
        region = {
          left: southwest[0]!,
          right: northeast[0]!,
          top: northeast[1]!,
          bottom: southwest[1]!,
        };
        zoneBounds.set(zone, region);
      }

      return region;
    },
  };

  const { candidates, zoneCount } = buildGridLabelCandidates(geometry, bounds, viewport);

  return layoutGridLabels(
    candidates,
    cornerCandidates(candidates, zoneCount, viewport.project),
    viewport,
    insets.map((rect) => ({
      x: rect.x + rect.width / 2,
      y: rect.y + rect.height / 2,
      halfWidth: rect.width / 2,
      halfHeight: rect.height / 2,
    })),
  );
}
