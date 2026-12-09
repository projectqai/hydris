import { Empty, EmptyTitle } from "@hydris/ui/empty-state";
import { useThemeColors } from "@hydris/ui/lib/theme";
import type { Entity } from "@projectqai/proto/world";
import { LinkStatus } from "@projectqai/proto/world";
import {
  Battery,
  Camera,
  CircleDot,
  Compass,
  Cpu,
  Gauge,
  ListTodo,
  MapPin,
  Package,
  Paperclip,
  Radar,
  RulerDimensionLine,
  Scan,
  Target,
  Wifi,
} from "lucide-react-native";
import type { ComponentType } from "react";
import { Text, View } from "react-native";

import { formatDeviceState } from "../../utils/format-entity";
import { TOOL } from "../../utils/map-paths";
import { readDrawing } from "../../utils/transform-entities";
import { getCameraFeeds } from "../video-stream/camera-feeds";

type ComponentsTabProps = {
  entity: Entity;
};

type ComponentDef = {
  icon: ComponentType<{ size: number; color: string; strokeWidth?: number }>;
  label: string;
  description: string;
};

function ComponentItem({ icon: Icon, label, description }: ComponentDef) {
  const t = useThemeColors();
  return (
    <View className="flex-row items-center gap-2 py-1.5">
      <View className="w-5 items-center">
        <Icon size={15} color={t.iconSubtle} strokeWidth={2} />
      </View>
      <View className="flex-1">
        <Text className="font-sans-medium text-foreground/80 text-xs">{label}</Text>
        <Text className="text-foreground/75 text-11">{description}</Text>
      </View>
    </View>
  );
}

function getActiveComponents(entity: Entity): ComponentDef[] {
  const components: ComponentDef[] = [];

  if (entity.track) {
    components.push({ icon: CircleDot, label: "Track", description: "Tracked object" });
  }
  if (entity.geo) {
    components.push({ icon: MapPin, label: "GeoSpatial", description: "Position data" });
  }
  if (entity.kinematics) {
    components.push({ icon: Gauge, label: "Kinematics", description: "Velocity & acceleration" });
  }
  if (entity.bearing) {
    components.push({ icon: Compass, label: "Bearing", description: "Azimuth & elevation" });
  }
  if (entity.camera) {
    const count = getCameraFeeds(entity).length;
    components.push({ icon: Camera, label: "Camera", description: `${count} feed(s)` });
  }
  if (entity.detection) {
    components.push({ icon: Target, label: "Detection", description: "Sensor detection" });
  }
  if (entity.link) {
    const statusLabel =
      entity.link.status === LinkStatus.LinkStatusConnected
        ? "Connected"
        : entity.link.status === LinkStatus.LinkStatusDegraded
          ? "Degraded"
          : entity.link.status === LinkStatus.LinkStatusLost
            ? "Lost"
            : "Unknown";
    components.push({ icon: Wifi, label: "Link", description: `Data link (${statusLabel})` });
  }
  if (entity.power) {
    const pct =
      entity.power.batteryChargeRemaining != null
        ? `${Math.round(entity.power.batteryChargeRemaining * 100)}%`
        : "—";
    components.push({ icon: Battery, label: "Power", description: `Battery ${pct}` });
  }
  if (entity.device) {
    const stateLabel = formatDeviceState(entity.device.state).label;
    components.push({ icon: Cpu, label: "Device", description: `Device (${stateLabel})` });
  }

  if (entity.device?.software?.software.length) {
    const count = entity.device.software.software.length;
    components.push({ icon: Package, label: "Software", description: `${count} entry(s)` });
  }
  if (entity.geo?.covariance) {
    components.push({ icon: Radar, label: "Position Covariance", description: "Covariance data" });
  }
  if (entity.locator) {
    components.push({ icon: Scan, label: "Locator", description: "Location reference" });
  }
  if (entity.taskable) {
    components.push({ icon: ListTodo, label: "Taskable", description: "Can execute tasks" });
  }
  const drawing = readDrawing(entity);
  if (drawing?.kind === "range" || drawing?.kind === "freeform") {
    components.push({
      icon: RulerDimensionLine,
      label: TOOL[drawing.kind].label,
      description: `${drawing.points.length} point(s)`,
    });
  }
  if (entity.artifact) {
    components.push({
      icon: Paperclip,
      label: "Artifact",
      description: entity.artifact.contentType || "Stored file",
    });
  }

  return components;
}

export function ComponentsTab({ entity }: ComponentsTabProps) {
  const components = getActiveComponents(entity);

  if (components.length === 0) {
    return (
      <Empty>
        <EmptyTitle>No components</EmptyTitle>
      </Empty>
    );
  }

  return (
    <View className="px-3 pt-3 pb-2">
      <Text className="text-foreground/75 text-11 mb-1 font-mono tracking-widest uppercase">
        Active Components ({components.length})
      </Text>
      {components.map((comp) => (
        <ComponentItem key={comp.label} {...comp} />
      ))}
    </View>
  );
}
