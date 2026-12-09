import type { RefObject } from "react";
import { create } from "zustand";

import type { MapViewRef } from "../map-view";

type FlyToTarget = {
  lat: number;
  lng: number;
  alt?: number;
  duration?: number;
  zoom?: number;
  commandId: number;
} | null;

type ViewState = { lat: number; lng: number; zoom: number };

type MapEngineState = {
  primaryRef: RefObject<MapViewRef | null> | null;
  flyToTarget: FlyToTarget;
  currentView: ViewState;
  currentViewport: { width: number; height: number } | null;
  pointerType: string | null;
};

const DEFAULT_VIEW: ViewState = { lat: 0, lng: 0, zoom: 2 };

const registeredRefs: RefObject<MapViewRef | null>[] = [];

export const useMapEngineStore = create<MapEngineState>()(() => ({
  primaryRef: null,
  flyToTarget: null,
  currentView: DEFAULT_VIEW,
  currentViewport: null,
  pointerType: null,
}));

export function registerMapRef(ref: RefObject<MapViewRef | null>) {
  if (registeredRefs.includes(ref)) return;
  registeredRefs.push(ref);

  if (registeredRefs.length === 1) {
    useMapEngineStore.setState({ primaryRef: ref });
  }
}

export function unregisterMapRef(ref: RefObject<MapViewRef | null>) {
  const idx = registeredRefs.indexOf(ref);

  if (idx === -1) return;
  registeredRefs.splice(idx, 1);
  const currentPrimary = useMapEngineStore.getState().primaryRef;

  if (currentPrimary === ref) {
    useMapEngineStore.setState({ primaryRef: registeredRefs[0] ?? null });
  }
}

export function setCurrentView(lat: number, lng: number, zoom: number) {
  useMapEngineStore.setState({ currentView: { lat, lng, zoom } });
}

export function setMapViewport(viewport: { width: number; height: number } | null) {
  useMapEngineStore.setState({ currentViewport: viewport });
}

export function setPointerType(pointerType: string) {
  useMapEngineStore.setState({ pointerType });
}

export function clearFlyToTarget() {
  useMapEngineStore.setState({ flyToTarget: null });
}

const getRef = () => useMapEngineStore.getState().primaryRef?.current ?? null;

let flyToCommandId = 0;

export const mapEngineActions = {
  zoomIn: () => getRef()?.zoomIn(),
  zoomOut: () => getRef()?.zoomOut(),
  flyTo: (lat: number, lng: number, alt?: number, duration?: number, zoom?: number) => {
    useMapEngineStore.setState({
      flyToTarget: { lat, lng, alt, duration, zoom, commandId: ++flyToCommandId },
    });
  },
  getView: () => useMapEngineStore.getState().currentView,
  getViewport: () => useMapEngineStore.getState().currentViewport,
};

export function useMapEngine() {
  return mapEngineActions;
}
