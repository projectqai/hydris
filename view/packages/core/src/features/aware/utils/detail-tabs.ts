import type { Entity } from "@projectqai/proto/world";

export function detailTabNames(entity: Entity): string[] {
  const hasLocation = !!(entity.bearing || entity.geo?.covariance);
  const hasInfo = !!(entity.symbol || entity.lifetime || entity.device?.software?.software.length);

  return [
    "overview",
    ...(hasLocation ? ["location"] : []),
    ...(hasInfo ? ["info"] : []),
    "components",
  ];
}

export function shownDetailTab(entity: Entity | undefined, tab: string): string {
  return entity && detailTabNames(entity).includes(tab) ? tab : "overview";
}
