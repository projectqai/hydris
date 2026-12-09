import type { PaneContent } from "@hydris/ui/layout/types";
import type { ComponentType } from "react";

import { CalibrationPane } from "./components/panes/calibration-pane";
import { ChatPane } from "./components/panes/chat-pane";
import { ContactReportsPane } from "./components/panes/contact-reports-pane";
import { EntityDetailsPane } from "./components/panes/entity-details-pane";
import { EntityListPane } from "./components/panes/entity-list-pane";
import { STRIP_PX } from "./components/panes/history-minimal";
import { HistoryPane } from "./components/panes/history-pane";
import { MapPane } from "./components/panes/map-pane";
import { AlertsPlaceholder } from "./components/panes/placeholder-panes";
import { EnvironmentWidget } from "./widgets/environment-widget";
import { EquipmentWidget } from "./widgets/equipment-widget";
import { VitalWidget } from "./widgets/vital-widget";

export const COMPONENT_REGISTRY: Record<string, ComponentType> = {
  mapPane: MapPane,
  entityList: EntityListPane,
  entityDetails: EntityDetailsPane,
  contactReports: ContactReportsPane,
  alerts: AlertsPlaceholder,
  chat: ChatPane,
  environment: EnvironmentWidget,
  vitals: VitalWidget,
  equipment: EquipmentWidget,
  scrubber: HistoryPane,
  cameraCalibration: CalibrationPane,
};

/**
 * When a widget collapses into its "expand" placeholder. By pane size, in px of the smaller side:
 * fully collapsed at `collapsed`, fading in from `fade`. By its share of the split: `fadeRatio` is
 * the ratio below which dragging the divider starts to collapse it. Thin strip widgets go smaller
 * than the defaults.
 */
export const COMPONENT_COLLAPSE_SIZES: Record<
  string,
  { collapsed: number; fade: number; fadeRatio?: number }
> = {
  // the timeline collapses to its own strip and never becomes the placeholder
  scrubber: { collapsed: 8, fade: 14, fadeRatio: 0.01 },
};

const COMPONENT_COLLAPSED_PX = new Map([["scrubber", STRIP_PX]]);

export function collapsedSizeOf(content: PaneContent) {
  return content.type === "component" ? COMPONENT_COLLAPSED_PX.get(content.componentId) : undefined;
}

export const COMPONENT_LABELS: Record<string, string> = {
  mapPane: "Map",
  entityList: "Entity List",
  entityDetails: "Detail",
  contactReports: "Contact Reports",
  alerts: "Alerts",
  chat: "Chat",
  environment: "Environment",
  vitals: "Vitals",
  equipment: "Equipment",
  scrubber: "History",
  cameraCalibration: "Calibration",
};
