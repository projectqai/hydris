import { toast } from "@hydris/ui/lib/sonner";
import { useEffect } from "react";
import { Platform, Vibration } from "react-native";

import { useEntityMutation } from "../../../lib/api/use-entity-mutation";
import { getLiveEntity } from "../../aware/store/entity-store";
import { type AlarmState, useAlarmStore } from "../alarm-store";
import { useAlarmAudio } from "../use-alarm-audio";
import { useAlarmEffects } from "../use-alarm-effects";
import { AlarmModal } from "./alarm-modal";

const VIBRATION_PATTERN = [500, 250, 500, 250, 500];

export function AlarmOverlay() {
  useAlarmEffects();
  const topAlarm = useAlarmStore((s) => s.getTopAlarm());
  const acknowledge = useAlarmStore((s) => s.acknowledge);
  const { pushDeviceConfig } = useEntityMutation();
  const player = useAlarmAudio();
  const isActive = !!topAlarm;

  useEffect(() => {
    if (!isActive) return;

    if (Platform.OS !== "web") {
      Vibration.vibrate(VIBRATION_PATTERN, true);
    }
    player.play();

    return () => {
      if (Platform.OS !== "web") {
        Vibration.cancel();
      }
      player.pause();
    };
  }, [isActive, player]);

  const handleAcknowledge = (alarm: AlarmState) => {
    acknowledge(alarm.sensorId);
    const entity = getLiveEntity(alarm.sensorId);
    if (!entity) return;
    const configValue = entity.config?.value ?? entity.configurable?.value;
    pushDeviceConfig(entity, { ...((configValue ?? {}) as object), cooldown: true }).catch(() =>
      toast.error(`Cooldown not set on ${alarm.sensorName}`),
    );
  };

  if (!topAlarm) return null;

  return <AlarmModal alarm={topAlarm} onAcknowledge={() => handleAcknowledge(topAlarm)} />;
}
