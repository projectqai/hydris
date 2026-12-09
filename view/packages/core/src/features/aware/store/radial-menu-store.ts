import type { Entity } from "@projectqai/proto/world";
import { create } from "zustand";

type OpenState = {
  // a copy taken on opening; it does not follow later updates of the entity
  readonly entity: Entity | null;
  readonly x: number;
  readonly y: number;
  readonly lat: number;
  readonly lng: number;
};

type RadialMenuStore = {
  readonly open: OpenState | null;
  readonly openFor: (entity: Entity | null, x: number, y: number, lat: number, lng: number) => void;
  readonly close: () => void;
};

export const useRadialMenuStore = create<RadialMenuStore>((set) => ({
  open: null,
  openFor: (entity, x, y, lat, lng) => set({ open: { entity, x, y, lat, lng } }),
  close: () => set({ open: null }),
}));
