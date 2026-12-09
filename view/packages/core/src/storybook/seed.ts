import { clearSavedHighlights } from "@hydris/ui/command-palette/use-list-nav";
import type { Entity } from "@projectqai/proto/world";
import type { StoreApi } from "zustand";

import type { ChatMessage } from "../features/aware/store/chat-store";
import { useChatStore } from "../features/aware/store/chat-store";
import { useEntityStore } from "../features/aware/store/entity-store";
import { useHistoryExportStore } from "../features/aware/store/history-export-store";
import { useHistoryStore } from "../features/aware/store/history-store";
import { useLeftPanelStore } from "../features/aware/store/left-panel-store";
import { useMapEngineStore } from "../features/aware/store/map-engine-store";
import { useMapModeStore } from "../features/aware/store/map-mode-store";
import { useMapStore } from "../features/aware/store/map-store";
import { useMissionKitStore } from "../features/aware/store/mission-kit-store";
import { useOverlayStore } from "../features/aware/store/overlay-store";
import { useSelectionStore } from "../features/aware/store/selection-store";
import { useTabStore } from "../features/aware/store/tab-store";
import { diffHistory } from "../features/aware/utils/history-frame";
import { useHistoryImportStore } from "../features/mission-pack/history-import-store";
import { useMissionHealthStore } from "../features/mission-pack/mission-health-store";
import type { AlarmState } from "../features/sensors/alarm-store";
import { useAlarmStore } from "../features/sensors/alarm-store";
import { isDetectionEntity } from "../lib/api/use-track-utils";
import { useStreamDownloads } from "../lib/use-stream-download";
import { nextFrame } from "./clock";
import { entityMap } from "./entities";

export function seed<T>(store: StoreApi<T>, state: Partial<T>) {
  store.setState(state);
}

type EntityStoreState = ReturnType<typeof useEntityStore.getState>;

export function seedEntities(entities: Entity[], state?: Partial<EntityStoreState>) {
  seed(useEntityStore, {
    entities: entityMap(entities),
    detectionEntityIds: new Set(entities.filter(isDetectionEntity).map((entity) => entity.id)),
    ...state,
  });
  useEntityStore.getState().resortEntities();
}

// Shows a recorded instant from the next frame on. Resolves to the function that returns to live.
export async function rewindTo(recorded: Entity[], at: number) {
  const { entities, applyHistory, resumeLive } = useEntityStore.getState();

  applyHistory(diffHistory(entities, recorded, at));
  await nextFrame();

  return resumeLive;
}

type ChatStoreState = ReturnType<typeof useChatStore.getState>;

export function seedChat(messages: ChatMessage[], state?: Partial<ChatStoreState>) {
  seed(useChatStore, {
    messages: new Map(messages.map((message) => [message.id, message])),
    sortedMessages: messages
      .filter((message) => !message.isReaction)
      .sort((a, b) => a.timestamp - b.timestamp),
    ...state,
  });
}

export function seedAlarms(alarms: AlarmState[]) {
  seed(useAlarmStore, {
    activeAlarms: new Map(alarms.map((alarm) => [alarm.sensorId, alarm])),
  });
}

function reset<T>(store: StoreApi<T>) {
  store.setState(store.getInitialState(), true);
}

export function resetStores() {
  reset(useAlarmStore);
  reset(useChatStore);
  reset(useEntityStore);
  reset(useLeftPanelStore);
  reset(useMapEngineStore);
  reset(useMapModeStore);
  reset(useMapStore);
  reset(useHistoryStore);
  reset(useHistoryExportStore);
  reset(useHistoryImportStore);
  reset(useMissionHealthStore);
  // Its reset action also clears module state.
  useMissionKitStore.getState().reset();
  reset(useOverlayStore);
  reset(useSelectionStore);
  reset(useStreamDownloads);
  reset(useTabStore);
  clearSavedHighlights();
}
