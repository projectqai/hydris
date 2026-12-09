import AsyncStorage from "@react-native-async-storage/async-storage";

import { worldClient } from "../../../lib/api/world-client";
import { useMissionHealthStore } from "../../mission-pack/mission-health-store";
import { STORAGE_KEY } from "../constants";
import { layoutResetRef } from "../hooks/layout-snapshot";
import { useChatStore } from "./chat-store";
import { useEntityStore } from "./entity-store";
import { useHistoryStore } from "./history-store";
import { useMapModeStore } from "./map-mode-store";
import { useMissionKitStore } from "./mission-kit-store";
import { useSelectionStore } from "./selection-store";

export async function resetWorld() {
  useMapModeStore.getState().exit("placement");
  await worldClient.hardReset({});

  useSelectionStore.getState().clearSelection();
  useMapModeStore.getState().resetWorld();
  useMissionKitStore.getState().reset();
  useMissionHealthStore.getState().clear();
  layoutResetRef.current?.();
  void AsyncStorage.removeItem(STORAGE_KEY);

  useHistoryStore.getState().goLive();
  useEntityStore.getState().reset();
  useChatStore.getState().reset();

  useEntityStore.getState().startStream();
  useChatStore.getState().startStream();

  void useMissionKitStore.getState().fetch();
}
