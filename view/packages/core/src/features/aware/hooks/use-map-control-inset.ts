import type { MapInset } from "@hydris/map-engine/types";
import type { RefObject } from "react";
import { useLayoutEffect, useMemo, useRef } from "react";
import type { LayoutRectangle, View } from "react-native";

type Measurable = Pick<View, "measureInWindow">;

export type ReportMapInset = (name: string, inset: MapInset | null) => void;

export function updateMapInset(
  previous: ReadonlyMap<string, MapInset>,
  name: string,
  inset: MapInset | null,
): ReadonlyMap<string, MapInset> {
  const current = previous.get(name);

  if (
    inset === null
      ? current === undefined
      : current?.x === inset.x &&
        current.y === inset.y &&
        current.width === inset.width &&
        current.height === inset.height
  ) {
    return previous;
  }

  const next = new Map(previous);

  if (inset === null) next.delete(name);
  else next.set(name, inset);

  return next;
}

export function createMapInsetMeasurement(
  name: string,
  originRef: RefObject<Measurable | null>,
  controlRef: RefObject<Measurable | null>,
  report: ReportMapInset,
) {
  let generation = 0;

  return {
    measure() {
      const request = ++generation;
      const origin = originRef.current;
      const control = controlRef.current;

      if (!origin || !control) return;
      origin.measureInWindow((x, y) => {
        if (request !== generation) return;
        control.measureInWindow((left, top, width, height) => {
          if (request !== generation) return;
          report(name, { x: left - x, y: top - y, width, height });
        });
      });
    },
    cancel() {
      generation += 1;
    },
  };
}

export function useMapControlInset(
  name: string,
  originRef: RefObject<View | null>,
  paneLayout: LayoutRectangle | null,
  report: ReportMapInset,
) {
  const ref = useRef<View>(null);

  const measurement = useMemo(
    () => createMapInsetMeasurement(name, originRef, ref, report),
    [name, originRef, report],
  );

  useLayoutEffect(() => {
    measurement.measure();

    return measurement.cancel;
  }, [measurement, paneLayout]);

  useLayoutEffect(
    () => () => {
      measurement.cancel();
      report(name, null);
    },
    [measurement, name, report],
  );

  return { ref, onLayout: measurement.measure };
}
