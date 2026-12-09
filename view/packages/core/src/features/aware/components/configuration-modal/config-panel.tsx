import type { JsonObject } from "@bufbuild/protobuf";
import { ControlButton } from "@hydris/ui/controls";
import { Empty, EmptyTitle } from "@hydris/ui/empty-state";
import { toast } from "@hydris/ui/lib/sonner";
import { useThemeColors } from "@hydris/ui/lib/theme";
import { fmtClock } from "@hydris/ui/lib/time-format";
import { cn, formatMinutesSeconds } from "@hydris/ui/lib/utils";
import { RadioGroup, RadioGroupItem } from "@hydris/ui/radio-group";
import { ScrollArea } from "@hydris/ui/scroll-area";
import { ScrollShadow } from "@hydris/ui/scroll-shadow";
import { SegmentedControl } from "@hydris/ui/segmented-control";
import type { DeviceClassOption, Entity } from "@projectqai/proto/world";
import { MapPin, Plus, Server, Timer, Trash2, X } from "lucide-react-native";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { Text, View } from "react-native";

import { errorMessage } from "../../../../lib/api/error-message";
import { useEntityMutation } from "../../../../lib/api/use-entity-mutation";
import {
  getConfigurableLabel,
  getDeviceName,
  getEntityName,
  isRepositionable,
  type Timestamp,
} from "../../../../lib/api/use-track-utils";
import { useNowSince } from "../../../../lib/use-now-since";
import { secondsLeft, useNowUntil } from "../../../../lib/use-now-until";
import { useOwnState } from "../../../mission/use-mission-state";
import { useConfigHandshake } from "../../hooks/use-config-handshake";
import { useEntityDelete } from "../../hooks/use-entity-delete";
import { useOwnTaskables } from "../../hooks/use-entity-taskables";
import { usePlacement } from "../../placement-context";
import { getLiveEntity, useEntityStore, useLiveEntity } from "../../store/entity-store";
import { useHistoryStore } from "../../store/history-store";
import { formatRelativeTime, getSharedTimestamp } from "../../utils/format-metrics";
import { ActionsSection } from "../entity-details/actions-section";
import { EntityHeader } from "../entity-header";
import { ErrorNotice } from "../error-notice";
import { hasSchemaFields, SchemaForm, SchemaFormActions, SchemaFormFields } from "../schema-form";
import { WaitingForApply } from "../waiting-for-apply";
import type { DataTab } from "./data-tabs";
import { DataTabContent, getDataTabs } from "./data-tabs";
import type { ConfigSelection } from "./use-config-tree";

export const NO_SCHEMA = "No schema available for this configuration";

export function FormScroll({
  contentContainerClassName,
  children,
}: {
  contentContainerClassName?: string;
  children: ReactNode;
}) {
  return (
    <ScrollShadow size="sm" className="flex-1">
      <ScrollArea
        className="flex-1"
        contentContainerClassName={contentContainerClassName}
        showsVerticalScrollIndicator={false}
        keyboardShouldPersistTaps="handled"
      >
        {children}
      </ScrollArea>
    </ScrollShadow>
  );
}

function useCooldownRemaining(until: number | undefined): string | null {
  const now = useNowUntil(until);
  const remaining = until ? secondsLeft(until, now) : 0;

  if (!until || remaining <= 0) return null;

  return formatMinutesSeconds(remaining);
}

export function ConfigurableSection({
  entity,
  header,
  pinActions = false,
}: {
  entity: Entity;
  header?: ReactNode;
  pinActions?: boolean;
}) {
  const taskables = useOwnTaskables(entity.id);
  const historyAt = useEntityStore((s) => s.historyAt);

  const top = (
    <>
      {header}
      <ActionsSection entityId={entity.id} taskables={taskables} className="px-4 pt-2" />
    </>
  );

  if (historyAt !== null) {
    return (
      <FormScroll>
        {top}
        <RecordedConfig entity={entity} at={historyAt} />
      </FormScroll>
    );
  }

  return <LiveConfigForm entity={entity} top={top} pinActions={pinActions} />;
}

// The past is read only. Editing happens on the live device.
function RecordedConfig({ entity, at }: { entity: Entity; at: number }) {
  const isLive = useLiveEntity(entity.id) !== undefined;
  // a reconnect empties the live world until its snapshot refills it
  const liveWorldKnown = useEntityStore((s) => s.stream.kind !== "connecting");
  const configurable = entity.configurable;

  return (
    <View className="py-2">
      <View className="gap-1 px-4 pt-2">
        <Text className="text-muted-foreground font-mono text-xs">{`Recorded at ${fmtClock(at)}`}</Text>
        {isLive && (
          <ControlButton
            onPress={() => useHistoryStore.getState().goLive()}
            label="Go live to edit"
            size="lg"
            fullWidth
            labelClassName="font-mono text-xs font-semibold uppercase"
            accessibilityLabel="Go live to edit"
          />
        )}
        {!isLive && liveWorldKnown && (
          <Text className="text-muted-foreground font-sans text-sm">Not in the live world</Text>
        )}
      </View>
      {configurable?.schema && hasSchemaFields(configurable.schema) ? (
        <SchemaForm
          schema={configurable.schema}
          value={entity.config?.value ?? configurable.value}
          disabled
        >
          <SchemaFormFields />
        </SchemaForm>
      ) : (
        <Empty variant="small">
          <EmptyTitle>{NO_SCHEMA}</EmptyTitle>
        </Empty>
      )}
    </View>
  );
}

function LiveConfigForm({
  entity,
  top,
  pinActions,
}: {
  entity: Entity;
  top: ReactNode;
  pinActions: boolean;
}) {
  const { pushDeviceConfig, removeDeviceConfig, isPending: mutationPending } = useEntityMutation();
  const liveEntity = useLiveEntity(entity.id);
  const configurable = liveEntity?.configurable;
  const handshake = useConfigHandshake(configurable);

  const cooldownUntil =
    typeof configurable?.value?.cooldownUntil === "number"
      ? configurable.value.cooldownUntil
      : undefined;

  const cooldownLabel = useCooldownRemaining(cooldownUntil);

  if (!configurable?.schema || !hasSchemaFields(configurable.schema)) {
    return (
      <FormScroll>
        {top}
        <Empty variant="small">
          <EmptyTitle>{NO_SCHEMA}</EmptyTitle>
        </Empty>
      </FormScroll>
    );
  }

  const configValue = liveEntity?.config?.value ?? configurable.value;
  const busy = handshake.busy || mutationPending;
  const isCooldownActive = configurable.value?.cooldown === true;
  const isOrphaned = !liveEntity?.device;

  const handleSubmit = async (value: JsonObject) => {
    if (!liveEntity || isOrphaned) return false;

    return handshake.push(() => pushDeviceConfig(liveEntity, value));
  };

  const handleRemove = async () => {
    if (!liveEntity) return;

    try {
      await removeDeviceConfig(liveEntity);
      toast.success("Configuration removed");
    } catch (err) {
      toast.error(errorMessage(err) || "Remove failed");
    }
  };

  const waiting = (
    <WaitingForApply
      overdue={handshake.overdue}
      configurable={configurable}
      className={cn("justify-center", !pinActions && "mt-3")}
    />
  );

  const actions = (
    <SchemaFormActions
      onSubmit={handleSubmit}
      onRemove={handleRemove}
      isPending={busy}
      isConfigured={!!liveEntity?.config}
      layout={pinActions ? "row" : "stack"}
    />
  );

  return (
    <SchemaForm
      schema={configurable.schema}
      value={configValue}
      disabled={isOrphaned}
      className="flex-1 p-0"
    >
      <FormScroll>
        {top}
        <View className="px-4 py-4">
          <SchemaFormFields />
          {isCooldownActive && (
            <ControlButton
              onPress={() => handleSubmit({ ...configValue, cooldown: false })}
              icon={Timer}
              label={cooldownLabel ? `Abort cooldown (${cooldownLabel})` : "Abort cooldown"}
              hoverVariant="destructive"
              disabled={busy || isOrphaned}
              loading={busy}
              size="lg"
              fullWidth
              labelClassName="font-mono text-xs font-semibold uppercase"
              className="mt-3"
              accessibilityLabel="Abort cooldown"
            />
          )}
          {!pinActions && waiting}
          {!pinActions && actions}
        </View>
      </FormScroll>
      {pinActions && (
        <>
          <View className="bg-surface-overlay/6 h-px" />
          <View className="gap-3 px-4 py-3">
            {waiting}
            {actions}
          </View>
        </>
      )}
    </SchemaForm>
  );
}

function ConfigEntityHeader({
  entity,
  classLabel,
  isAddMode,
  onAddPress,
  onDeletePress,
  onPositionPress,
  metricsTimestamp,
}: {
  entity: Entity;
  classLabel?: string;
  isAddMode?: boolean;
  onAddPress?: () => void;
  onDeletePress?: () => void;
  onPositionPress?: () => void;
  metricsTimestamp: Timestamp | null;
}) {
  const name = classLabel ? getDeviceName(entity) : getEntityName(entity);
  const subtitle = classLabel && classLabel !== name ? classLabel : entity.id;
  const AddIcon = isAddMode ? X : Plus;
  const own = useOwnState(entity);
  const now = useNowSince(metricsTimestamp);

  return (
    <>
      <EntityHeader
        entity={entity}
        title={name}
        subtitle={subtitle}
        timestamp={metricsTimestamp ? formatRelativeTime(metricsTimestamp, now) : undefined}
        className="px-5 py-4"
      >
        {onPositionPress && (
          <ControlButton
            onPress={onPositionPress}
            icon={MapPin}
            label="Position"
            size="sm"
            accessibilityLabel="Set position on map"
          />
        )}
        {onAddPress && (
          <ControlButton
            onPress={onAddPress}
            icon={AddIcon}
            label={isAddMode ? "Cancel" : "Add"}
            hoverVariant={isAddMode ? undefined : "success"}
            size="sm"
            accessibilityLabel={isAddMode ? "Cancel" : "Add"}
          />
        )}
        {onDeletePress && (
          <ControlButton
            onPress={onDeletePress}
            icon={Trash2}
            label="Delete"
            hoverVariant="destructive"
            size="sm"
            accessibilityLabel="Delete"
          />
        )}
      </EntityHeader>

      {own.error && <ErrorNotice className="mx-5 mb-2">{`${own.label}: ${own.error}`}</ErrorNotice>}
    </>
  );
}

export function AddDeviceView({
  parentName,
  parentId,
  options,
  onCreated,
}: {
  parentName: string;
  parentId: string;
  options: DeviceClassOption[];
  onCreated: (entityId: string) => void;
}) {
  const { createDevice, isPending } = useEntityMutation();
  const [selected, setSelected] = useState(options[0]!.class);

  const handleCreate = async () => {
    const opt = options.find((o) => o.class === selected) ?? options[0]!;

    try {
      const newId = await createDevice(parentId, opt.class);
      toast.success(`Created ${opt.label || opt.class}`);
      onCreated(newId);
    } catch (err) {
      toast.error(errorMessage(err) || "Failed to create device");
    }
  };

  const selectedOpt = options.find((o) => o.class === selected) ?? options[0]!;
  const selectedLabel = selectedOpt.label || selectedOpt.class;

  return (
    <View className="gap-3 px-4 py-4">
      <Text className="text-muted-foreground font-sans text-sm">Add device to {parentName}</Text>

      {options.length > 1 ? (
        <RadioGroup value={selected} onValueChange={setSelected} accessibilityLabel="Device class">
          {options.map((o) => (
            <RadioGroupItem key={o.class} value={o.class}>
              {o.label || o.class}
            </RadioGroupItem>
          ))}
        </RadioGroup>
      ) : (
        <Text className="font-sans-medium text-foreground text-sm">{selectedLabel}</Text>
      )}

      {selectedOpt.description ? (
        <Text className="text-muted-foreground font-sans text-xs">{selectedOpt.description}</Text>
      ) : null}

      <ControlButton
        onPress={handleCreate}
        label={`Create ${selectedLabel}`}
        disabled={isPending}
        loading={isPending}
        variant="success"
        size="lg"
        fullWidth
        labelClassName="font-mono text-xs font-semibold uppercase"
        accessibilityLabel={`Create ${selectedLabel}`}
      />
    </View>
  );
}

export function ConfigPanel({
  selection,
  onCreated,
  defaultAddMode = false,
  pinActions = false,
}: {
  selection: ConfigSelection;
  onCreated?: (entityId: string) => void;
  defaultAddMode?: boolean;
  pinActions?: boolean;
}) {
  const t = useThemeColors();
  const entityId = selection?.entityId ?? null;
  const entity = useEntityStore((s) => (entityId ? s.entities.get(entityId) : undefined));

  const liveButNotRecorded = useEntityStore(
    (s) => s.historyAt !== null && !!entityId && getLiveEntity(entityId) !== undefined,
  );

  const { enterPlacement, canPlace } = usePlacement();
  const [isAddMode, setIsAddMode] = useState(defaultAddMode);
  const [panelTab, setPanelTab] = useState<"config" | DataTab>("config");
  const { request: requestDelete, dialog: deleteDialog } = useEntityDelete();

  const prevEntityId = useRef(entityId);

  useEffect(() => {
    if (entityId !== prevEntityId.current) {
      setIsAddMode(false);
      prevEntityId.current = entityId;
    }
  }, [entityId]);

  const isChildDevice = !!entity?.device?.parent;

  const handleDeletePress =
    isChildDevice && entity ? () => requestDelete(entity, "Delete device") : undefined;

  if (!selection) {
    return (
      <View className="flex-1 items-center justify-center gap-3 px-6">
        <Server size={32} strokeWidth={1} color={t.iconMuted} />
        <Text className="text-muted-foreground text-center font-sans text-sm">
          Select a source to view its configuration
        </Text>
      </View>
    );
  }

  if (!entity) {
    return (
      <View className="flex-1 items-center justify-center gap-3 px-6">
        <Text className="text-muted-foreground font-sans text-sm">
          {liveButNotRecorded ? "Not in this recorded instant" : "Entity no longer available"}
        </Text>
      </View>
    );
  }

  const deviceClasses = entity.configurable?.supportedDeviceClasses ?? [];
  const entityName = getEntityName(entity);
  const cfgLabel = getConfigurableLabel(entity);

  const hasSchema =
    entity.configurable?.schema && Object.keys(entity.configurable.schema).length > 0;

  const metrics = entity.metric?.metrics ?? [];
  const sharedTs = getSharedTimestamp(metrics);

  const handleAddPress = () => setIsAddMode((v) => !v);

  const handleCreated = (newId: string) => {
    setIsAddMode(false);
    onCreated?.(newId);
  };

  const showAddMode = isAddMode && deviceClasses.length > 0;

  const tabs = [
    ...(hasSchema ? [{ id: "config" as const, label: "Config" }] : []),
    ...getDataTabs(entity),
  ];

  const activeTab = tabs.some((t) => t.id === panelTab) ? panelTab : (tabs[0]?.id ?? "config");

  const header = (
    <View key="header">
      <ConfigEntityHeader
        entity={entity}
        classLabel={hasSchema ? cfgLabel : undefined}
        isAddMode={isAddMode}
        onAddPress={deviceClasses.length > 0 ? handleAddPress : undefined}
        onDeletePress={handleDeletePress}
        onPositionPress={
          isRepositionable(entity) && canPlace ? () => enterPlacement(entity) : undefined
        }
        metricsTimestamp={sharedTs}
      />
      <View className="bg-surface-overlay/6 h-px" />
    </View>
  );

  const top = [
    header,
    tabs.length > 1 && (
      <SegmentedControl key="tabs" tabs={tabs} activeTab={activeTab} onTabChange={setPanelTab} />
    ),
  ];

  let body: ReactNode;

  if (showAddMode) {
    body = (
      <FormScroll>
        {header}
        <AddDeviceView
          parentName={entityName}
          parentId={entity.id}
          options={deviceClasses}
          onCreated={handleCreated}
        />
      </FormScroll>
    );
  } else if (tabs.length === 0) {
    body = (
      <FormScroll>
        {header}
        <View className="items-center justify-center gap-2 px-4 py-8">
          <Text className="text-muted-foreground font-sans text-sm">
            Select a configurable from the sidebar
          </Text>
        </View>
      </FormScroll>
    );
  } else if (activeTab === "config") {
    body = (
      <ConfigurableSection key={entity.id} entity={entity} header={top} pinActions={pinActions} />
    );
  } else {
    body = (
      <FormScroll>
        {top}
        <DataTabContent tab={activeTab} entity={entity} sharedTimestamp={sharedTs} />
      </FormScroll>
    );
  }

  return (
    <View className="flex-1">
      {body}
      {deleteDialog}
    </View>
  );
}
