import type { DescField, DescMessage } from "@bufbuild/protobuf";
import type { ReflectMessage } from "@bufbuild/protobuf/reflect";
import { reflect } from "@bufbuild/protobuf/reflect";
import type { BadgeVariant } from "@hydris/ui/badge";
import {
  ClassificationConfidenceSchema,
  ClassificationTaxonomySchema,
} from "@projectqai/proto/taxonomy";
import type { Entity } from "@projectqai/proto/world";
import { ClassificationIdentity, EntitySchema } from "@projectqai/proto/world";
import { format } from "date-fns";

export type TrackStatus = "Blue" | "Red" | "Neutral" | "Unknown" | "Unclassified";
export type Timestamp = { seconds: bigint; nanos: number };

/**
 * Convert protobuf Timestamp to milliseconds since epoch
 */
export function timestampToMs(timestamp?: Timestamp): number {
  if (!timestamp) return 0;
  return Number(timestamp.seconds) * 1000 + Math.floor((timestamp.nanos || 0) / 1_000_000);
}

// the engine only advances lifetime.fresh when the producer sends it, so a producer that still
// writes the deprecated lastMeasured leaves fresh at its first sighting
export function getLastSeen(entity: Entity): Timestamp | undefined {
  const fresh = entity.lifetime?.fresh;
  const measured = entity.detection?.lastMeasured;

  return timestampToMs(measured) > timestampToMs(fresh) ? measured : fresh;
}

export function getTrackStatus(entity: Entity): TrackStatus {
  return identityStatus(entity.classification?.identity);
}

export function identityStatus(identity: ClassificationIdentity | undefined): TrackStatus {
  switch (identity) {
    case ClassificationIdentity.ClassificationIdentityFriend:
      return "Blue";
    case ClassificationIdentity.ClassificationIdentityHostile:
    case ClassificationIdentity.ClassificationIdentitySuspect:
      return "Red";
    case ClassificationIdentity.ClassificationIdentityNeutral:
      return "Neutral";
    case ClassificationIdentity.ClassificationIdentityUnknown:
    case ClassificationIdentity.ClassificationIdentityPending:
      return "Unknown";
    default:
      return "Unclassified";
  }
}

/**
 * Convert track status to badge variant using MILSYMBOL colors
 */
export function getStatusBadgeVariant(status: TrackStatus): BadgeVariant {
  if (status === "Blue") return "affiliation-blue";
  if (status === "Red") return "affiliation-red";
  if (status === "Neutral") return "affiliation-neutral";
  return "affiliation-unknown";
}

export function formatAltitude(altitudeMeters?: number): string {
  if (altitudeMeters == null) return "N/A";
  return `${Math.round(altitudeMeters)}m`;
}

export function formatTime(timestamp?: Timestamp): string {
  if (!timestamp) return "--:--:--";
  return format(new Date(timestampToMs(timestamp)), "HH:mm:ss");
}

export function getEntityName(entity: Entity): string {
  return entity.label || entity.id;
}

// the configurable label names a device's class, so it only stands in for a missing own label
export function getDeviceName(entity: Entity): string {
  return entity.label || entity.configurable?.label || entity.id;
}

export function getConfigurableLabel(entity: Entity): string {
  return entity.configurable?.label ?? getEntityName(entity);
}

export function getTaskableLabel(entity: Entity): string {
  return entity.taskable?.label || getEntityName(entity);
}

export function getEntityError(entity: Entity): string | undefined {
  return entity.configurable?.error || entity.device?.error || undefined;
}

/**
 * Tracks are entities marked with the TrackComponent: placed on the map,
 * or seen in a camera's image (a detection, with no place to put it).
 */
export function isTrack(entity: Entity): boolean {
  return !!(entity.symbol && entity.track && (entity.geo || entity.detection));
}

const ASSET_FIELDS = ["device", "symbol"] as const;

export const ASSET_COMPONENTS = ASSET_FIELDS.map((name) => EntitySchema.field[name].number);

/**
 * Assets are entities with a device and a symbol. Gated on device.state,
 * not just the device component, so it holds if state becomes optional.
 */
export function isAsset(entity: Entity): boolean {
  for (const name of ASSET_FIELDS) if (entity[name] == null) return false;

  return entity.device?.state != null;
}

/**
 * Repositionable entities can be placed or moved on the map by the user.
 */
export function isRepositionable(entity: Entity): boolean {
  return entity.symbol != null && entity.pose == null;
}

/**
 * Detections are entities marked with the DetectionComponent (contact reports).
 */
export function isDetectionEntity(entity: Entity): boolean {
  return entity.detection != null;
}

function primaryTaxonomy(entity: Entity) {
  return entity.classification?.taxonomy?.find((t) => t.kind.case != null);
}

export function formatCaseLabel(name: string): string {
  const spaced = name.replace(/([a-z])([A-Z])/g, "$1 $2");

  return spaced.charAt(0).toUpperCase() + spaced.slice(1);
}

/**
 * Asset category is the taxonomy kind's own name, title-cased, so a new kind
 * needs no client change. Entities the engine leaves unclassified get their
 * own bucket.
 */
export function getAssetCategory(entity: Entity): string {
  const kind = primaryTaxonomy(entity)?.kind.case;

  return kind ? formatCaseLabel(kind) : "Unclassified";
}

export type TaxonomyEntry = { path: string[]; confidence?: number };

export type TaxonomyLabel = { text: string; tailLength: number };

const TAXONOMY_SEPARATOR = " · ";

export function formatTaxonomyPath(path: string[]): TaxonomyLabel {
  const last = path.at(-1) ?? "";

  return {
    text: path.join(TAXONOMY_SEPARATOR),
    tailLength: TAXONOMY_SEPARATOR.trimStart().length + last.length,
  };
}

function toTaxonomyPath(message: ReflectMessage): string[] {
  return message.fields.flatMap((field) =>
    field.fieldKind === "message" &&
    field.message !== ClassificationConfidenceSchema &&
    message.isSet(field)
      ? [formatCaseLabel(field.localName), ...toTaxonomyPath(message.get(field))]
      : [],
  );
}

/**
 * A taxonomy as the history names it, its proto field names joined by dots ("vehicle.unmanned.air"),
 * labelled as an entity's taxonomy is ("Vehicle · Unmanned · Air").
 */
export function formatTaxonomyKey(key: string): string {
  if (key === "") return "Unclassified";

  const path: string[] = [];
  // the key lists a field and then the fields set inside it, so a name the innermost message lacks
  // belongs to a message further up
  const open: DescMessage[] = [ClassificationTaxonomySchema];

  for (const name of key.split(".")) {
    let field: DescField | undefined;

    while (open.length > 0 && !field) {
      field = open.at(-1)!.fields.find((f) => f.name === name);

      if (!field) open.pop();
    }

    path.push(formatCaseLabel(field?.localName ?? name));

    if (field?.fieldKind === "message") open.push(field.message);
  }

  return formatTaxonomyPath(path).text;
}

export function getTaxonomyEntries(entity: Entity): TaxonomyEntry[] {
  return (entity.classification?.taxonomy ?? []).flatMap((taxonomy) => {
    const path = toTaxonomyPath(reflect(ClassificationTaxonomySchema, taxonomy));

    if (path.length === 0) return [];

    return [{ path, confidence: taxonomy.confidence?.confidence || undefined }];
  });
}

export function getDetectionLabel(entity: Entity): TaxonomyLabel | null {
  const primary = primaryTaxonomy(entity);

  if (!primary) return null;

  return formatTaxonomyPath(toTaxonomyPath(reflect(ClassificationTaxonomySchema, primary)));
}

// SIDC battle-dimension position [2]. rank orders space, air, ground, sea, subsurface for sorting.
const SIDC_DIMENSION: Record<string, { label: string; rank: number }> = {
  P: { label: "Space", rank: 2 },
  A: { label: "Air", rank: 3 },
  G: { label: "Ground", rank: 4 },
  S: { label: "Sea Surface", rank: 5 },
  U: { label: "Subsurface", rank: 6 },
};

/** Battle dimension label from the engine-populated SIDC position [2]. */
export function getBattleDimension(entity: Entity): string {
  const char = entity.symbol?.milStd2525C?.[2]?.toUpperCase();

  return char ? (SIDC_DIMENSION[char]?.label ?? "Unknown") : "Unknown";
}

/** Battle dimension as a sortable rank, zero when the entity carries no dimension. */
export function getBattleDimensionRank(entity: Entity): number {
  const char = entity.symbol?.milStd2525C?.[2]?.toUpperCase();

  return char ? (SIDC_DIMENSION[char]?.rank ?? 0) : 0;
}
