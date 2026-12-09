import { useThemeColors } from "@hydris/ui/lib/theme";
import { cn } from "@hydris/ui/lib/utils";
import { Progress, ProgressIndicator, ProgressTrack } from "@hydris/ui/progress";
import type { Metric } from "@projectqai/proto/metrics";
import { MetricUnit } from "@projectqai/proto/metrics";
import type { Entity } from "@projectqai/proto/world";
import type { LucideIcon } from "lucide-react-native";
import {
  BarChart3,
  Box,
  Cloud,
  Gauge,
  HeartPulse,
  Move3d,
  ShieldAlert,
  Wifi,
  Wind,
  Zap,
} from "lucide-react-native";
import { Text, View } from "react-native";

import type { Timestamp } from "../../../../lib/api/use-track-utils";
import { useNowSince } from "../../../../lib/use-now-since";
import { useEntityStore } from "../../store/entity-store";
import type { MetricCategory } from "../../utils/format-metrics";
import {
  formatMetricValue,
  formatRelativeTime,
  getMetricLabel,
  getMetricValue,
  getMetricVisual,
  getSharedTimestamp,
  groupMetricsByCategory,
} from "../../utils/format-metrics";

const CATEGORY_ICONS: Record<MetricCategory, LucideIcon> = {
  environmental: Cloud,
  electrical: Zap,
  spatial: Move3d,
  network: Wifi,
  airQuality: Wind,
  cbrn: ShieldAlert,
  vital: HeartPulse,
  equipment: Gauge,
  general: Box,
};

export function MetricsSection({
  entity,
  sharedTimestamp,
}: {
  entity: Entity;
  sharedTimestamp: Timestamp | null;
}) {
  const t = useThemeColors();
  const liveEntity = useEntityStore((s) => s.entities.get(entity.id));
  const metrics = liveEntity?.metric?.metrics ?? [];

  if (metrics.length === 0) {
    return (
      <View className="items-center justify-center gap-2 px-4 py-8">
        <BarChart3 size={24} strokeWidth={1.5} color={t.iconMuted} />
        <Text className="text-muted-foreground font-sans text-sm">No metrics available</Text>
      </View>
    );
  }

  const groups = groupMetricsByCategory(metrics);
  const multiGroup = groups.length > 1;

  return (
    <View className="py-2">
      {groups.map((group, gi) => {
        const groupTimestamp =
          multiGroup && !sharedTimestamp
            ? getSharedTimestamp(group.metrics, { strict: false })
            : null;
        const showPerRow = !sharedTimestamp && !groupTimestamp;

        return (
          <View key={group.category}>
            {multiGroup && (
              <SectionHeader
                category={group.category}
                label={group.label}
                first={gi === 0}
                timestamp={groupTimestamp}
              />
            )}
            {group.metrics.map((metric, i) => (
              <MetricRow
                key={metric.id ?? `${gi}-${i}`}
                metric={metric}
                showTimestamp={showPerRow}
              />
            ))}
          </View>
        );
      })}
    </View>
  );
}

function SectionHeader({
  category,
  label,
  first,
  timestamp,
}: {
  category: MetricCategory;
  label: string;
  first: boolean;
  timestamp: Timestamp | null;
}) {
  const t = useThemeColors();
  const Icon = CATEGORY_ICONS[category];
  const now = useNowSince(timestamp);
  const age = timestamp ? formatRelativeTime(timestamp, now) : undefined;

  return (
    <View
      accessible
      accessibilityRole="header"
      accessibilityLabel={age ? `${label}, ${age}` : label}
      className={cn(
        "flex-row items-center gap-1.5 px-5 pt-3 pb-1",
        !first && "border-foreground/10 border-t",
      )}
    >
      <Icon size={12} strokeWidth={2} color={t.iconSubtle} />
      <Text className="text-foreground/75 text-11 font-mono tracking-widest uppercase">
        {label}
      </Text>
      {age && (
        <>
          <View className="flex-1" />
          <Text className="text-muted-foreground font-mono text-xs">{age}</Text>
        </>
      )}
    </View>
  );
}

function metricA11yLabel(metric: Metric, age: string | undefined): string {
  const base = `${getMetricLabel(metric)}: ${formatMetricValue(metric)}`;

  if (!age) return base;

  return `${base}, ${age}`;
}

function MetricTimestamp({ age }: { age: string | undefined }) {
  if (!age) return null;
  return (
    <Text className="text-muted-foreground shrink-0 text-right font-mono text-xs" numberOfLines={1}>
      {age}
    </Text>
  );
}

type RowProps = { metric: Metric; age: string | undefined; showTimestamp: boolean };

function MetricRow({ metric, showTimestamp }: { metric: Metric; showTimestamp: boolean }) {
  const now = useNowSince(metric.measuredAt);
  const age = metric.measuredAt ? formatRelativeTime(metric.measuredAt, now) : undefined;
  const visual = getMetricVisual(metric);

  const row = { metric, age, showTimestamp };

  if (visual === "gauge") return <GaugeRow {...row} />;

  return <ValueRow {...row} />;
}

function ValueRow({ metric, age, showTimestamp }: RowProps) {
  return (
    <View
      accessible
      accessibilityLabel={metricA11yLabel(metric, age)}
      className="flex-row items-baseline justify-between px-5 py-2"
    >
      <Text className="text-foreground/80 flex-1 font-sans text-sm" numberOfLines={1}>
        {getMetricLabel(metric)}
      </Text>
      <View className="flex-row items-baseline gap-2">
        <Text className="text-foreground font-mono text-sm">{formatMetricValue(metric)}</Text>
        {showTimestamp && <MetricTimestamp age={age} />}
      </View>
    </View>
  );
}

function GaugeRow({ metric, age, showTimestamp }: RowProps) {
  let value = getMetricValue(metric);
  if (metric.unit === MetricUnit.MetricUnitRatio) value *= 100;

  return (
    <Progress
      value={value}
      accessibilityLabel={metricA11yLabel(metric, age)}
      className="gap-1.5 px-5 py-2"
    >
      <View className="flex-row items-baseline justify-between">
        <Text className="text-foreground/80 flex-1 font-sans text-sm" numberOfLines={1}>
          {getMetricLabel(metric)}
        </Text>
        <View className="flex-row items-baseline gap-2">
          <Text className="text-foreground font-mono text-sm">{formatMetricValue(metric)}</Text>
          {showTimestamp && <MetricTimestamp age={age} />}
        </View>
      </View>
      <ProgressTrack>
        <ProgressIndicator />
      </ProgressTrack>
    </Progress>
  );
}
