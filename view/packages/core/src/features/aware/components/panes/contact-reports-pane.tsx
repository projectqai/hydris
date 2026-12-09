"use no memo";

import { Empty, EmptyDescription, EmptyMedia, EmptyTitle } from "@hydris/ui/empty-state";
import { useThemeColors } from "@hydris/ui/lib/theme";
import type { Entity } from "@projectqai/proto/world";
import { FlashList } from "@shopify/flash-list";
import { Clock, Compass, Radar, Radio, Trash2 } from "lucide-react-native";
import { memo, useRef, useState } from "react";
import { Pressable, Text, View } from "react-native";

import {
  formatTime,
  getDetectionLabel,
  getEntityName,
  getLastSeen,
} from "../../../../lib/api/use-track-utils";
import { ENTITY_NAV_PARAMS, useUrlParams } from "../../../../lib/use-url-params";
import { EntityCardParts } from "../../entity-track-card";
import { useClearDetections } from "../../hooks/use-clear-detections";
import { selectDetections, useEntityStore } from "../../store/entity-store";
import { useMapEngine } from "../../store/map-engine-store";
import { useSelectionStore } from "../../store/selection-store";
import { extractShape, shapeCentroid } from "../../utils/transform-entities";

const { Root, Header, Row, DataItem, SourceItem } = EntityCardParts;

type ContactCardProps = {
  entity: Entity;
  isSelected?: boolean;
  onPress?: () => void;
};

function ContactCard({ entity, isSelected, onPress }: ContactCardProps) {
  const classification = entity.detection?.classification;
  const detectionLabel = getDetectionLabel(entity);
  const detectorId = entity.detection?.detectorEntityId;
  const detectorName = useEntityStore((s) => {
    const detector = detectorId ? s.entities.get(detectorId) : undefined;

    return detector ? getEntityName(detector) : undefined;
  });
  const azimuth = entity.bearing?.azimuth;
  const time = formatTime(getLastSeen(entity));
  const title = detectionLabel?.text || classification || getEntityName(entity);

  return (
    <Root isSelected={isSelected} onPress={onPress}>
      <Header title={title} tailLength={detectionLabel?.tailLength} />
      {detectorName && (
        <Row>
          <SourceItem icon={Radio} value={detectorName} />
        </Row>
      )}
      <Row>
        {azimuth !== undefined && <DataItem icon={Compass} value={`${azimuth.toFixed(0)}°`} />}
        {time && <DataItem icon={Clock} value={time} />}
      </Row>
    </Root>
  );
}

const PAGE_SIZE = 200;
const FOLLOW_NEWEST_THRESHOLD = 40;

function ContactReportsPaneComponent() {
  const detections = useEntityStore(selectDetections);
  const select = useSelectionStore((s) => s.select);
  const selectedEntityId = useSelectionStore((s) => s.selectedEntityId);
  const mapEngine = useMapEngine();
  const { clearParams } = useUrlParams();
  const [displayCount, setDisplayCount] = useState(PAGE_SIZE);
  const [atTop, setAtTop] = useState(true);
  const listRef = useRef<any>(null);
  const { request: requestClear, dialog: clearDialog } = useClearDetections();
  const t = useThemeColors();

  const displayed = detections.slice(0, displayCount);
  const hasMore = displayed.length < detections.length;

  const handlePress = (entity: Entity) => {
    clearParams(ENTITY_NAV_PARAMS);
    if (selectedEntityId === entity.id) {
      select(null);
    } else {
      select(entity.id);
      const geo = entity.geo;
      const shape = !geo ? extractShape(entity) : undefined;
      const centroid = shape ? shapeCentroid(shape) : undefined;
      const target = geo
        ? { lat: geo.latitude, lng: geo.longitude, alt: geo.altitude ?? 0 }
        : centroid;
      if (target) {
        const currentZoom = mapEngine.getView()?.zoom ?? 10;
        const targetZoom = Math.max(currentZoom, 14);
        mapEngine.flyTo(target.lat, target.lng, target.alt ?? 0, 1.5, targetZoom);
      }
    }
  };

  return (
    <View className="flex-1 select-none">
      <View className="border-foreground/5 flex-row items-center justify-between border-b px-3 pt-2 pb-2">
        <Text numberOfLines={1} className="font-sans-medium text-foreground/70 shrink text-sm">
          Contact Reports
        </Text>
        {detections.length > 0 && (
          <Pressable
            onPress={requestClear}
            accessibilityRole="button"
            aria-label="Clear contact reports"
            hitSlop={6}
            className="hover:bg-glass-hover active:bg-surface-overlay/12 -my-1 -mr-1.5 flex-row items-center gap-1.5 rounded px-1.5 py-1"
          >
            <Trash2 aria-hidden size={14} strokeWidth={1.5} color={t.iconSubtle} />
            <Text className="font-sans-medium text-foreground/70 text-sm">Clear</Text>
          </Pressable>
        )}
      </View>
      {detections.length === 0 ? (
        <Empty>
          <EmptyMedia icon={Radar} />
          <EmptyTitle>No contact reports</EmptyTitle>
          <EmptyDescription>Waiting for sensor detections</EmptyDescription>
        </Empty>
      ) : (
        <FlashList
          ref={listRef}
          data={displayed}
          extraData={selectedEntityId}
          renderItem={({ item }) => (
            <ContactCard
              entity={item}
              isSelected={selectedEntityId === item.id}
              onPress={() => handlePress(item)}
            />
          )}
          keyExtractor={(item) => item.id}
          drawDistance={500}
          // Holding position at the top would push new reports above the viewport.
          maintainVisibleContentPosition={{ disabled: atTop }}
          onScroll={(e) => {
            const next = e.nativeEvent.contentOffset.y < FOLLOW_NEWEST_THRESHOLD;

            if (next !== atTop) setAtTop(next);
          }}
          contentContainerStyle={{ paddingVertical: 8, paddingHorizontal: 12 }}
          showsVerticalScrollIndicator
          onEndReached={hasMore ? () => setDisplayCount((c) => c + PAGE_SIZE) : undefined}
          onEndReachedThreshold={0.5}
        />
      )}
      {clearDialog}
    </View>
  );
}

export const ContactReportsPane = memo(ContactReportsPaneComponent);
