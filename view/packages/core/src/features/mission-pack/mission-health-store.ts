import type { MissionPack } from "@projectqai/proto/world";
import { create } from "zustand";

import { worldClient } from "../../lib/api/world-client";

export type MissionStatus =
  | { kind: "loading" }
  | { kind: "unreachable" }
  | { kind: "none" }
  | { kind: "loaded"; mission: MissionPack };

type MissionHealthState = {
  status: MissionStatus;
  refresh: () => Promise<void>;
  clear: () => void;
};

export const useMissionHealthStore = create<MissionHealthState>((set) => ({
  status: { kind: "loading" },
  refresh: async () => {
    try {
      const res = await worldClient.getLocalNode({});
      const mission = res.entity?.device?.node?.mission;

      set({ status: mission ? { kind: "loaded", mission } : { kind: "none" } });
    } catch {
      set({ status: { kind: "unreachable" } });
    }
  },
  clear: () => set({ status: { kind: "none" } }),
}));
