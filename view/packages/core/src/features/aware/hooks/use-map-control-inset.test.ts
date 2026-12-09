import type { MapInset } from "@hydris/map-engine/types";
import type { View } from "react-native";
import { describe, expect, it, vi } from "vitest";

import {
  createMapInsetMeasurement,
  type ReportMapInset,
  updateMapInset,
} from "./use-map-control-inset";

function measurable() {
  const callbacks: Parameters<View["measureInWindow"]>[0][] = [];

  return {
    ref: {
      current: {
        measureInWindow: (callback: Parameters<View["measureInWindow"]>[0]) => {
          callbacks.push(callback);
        },
      },
    },
    callbacks,
  };
}

function collector() {
  let insets: ReadonlyMap<string, MapInset> = new Map();

  const report: ReportMapInset = (name, inset) => {
    insets = updateMapInset(insets, name, inset);
  };

  return {
    report,
    get insets() {
      return insets;
    },
  };
}

describe("map control inset measurement", () => {
  it("subtracts the map origin from fractional window coordinates", () => {
    const origin = measurable();
    const control = measurable();
    const collected = collector();

    const measurement = createMapInsetMeasurement(
      "tools",
      origin.ref,
      control.ref,
      collected.report,
    );

    measurement.measure();
    origin.callbacks[0]!(319.25, 81.5, 717, 379);
    control.callbacks[0]!(984.5, 93.75, 40.25, 232.5);

    expect(collected.insets.get("tools")).toEqual({
      x: 665.25,
      y: 12.25,
      width: 40.25,
      height: 232.5,
    });
  });

  it("rejects an older control callback after a newer measurement settles", () => {
    const origin = measurable();
    const control = measurable();
    const collected = collector();

    const measurement = createMapInsetMeasurement(
      "tools",
      origin.ref,
      control.ref,
      collected.report,
    );

    measurement.measure();
    origin.callbacks[0]!(319, 81, 717, 379);
    measurement.measure();
    origin.callbacks[1]!(319, 81, 473, 379);
    control.callbacks[1]!(740, 93, 40, 232);
    control.callbacks[0]!(984, 93, 40, 232);

    expect(collected.insets.get("tools")).toEqual({
      x: 421,
      y: 12,
      width: 40,
      height: 232,
    });
  });

  it("rejects an older origin callback before measuring the control", () => {
    const origin = measurable();
    const control = measurable();
    const report = vi.fn<ReportMapInset>();
    const measurement = createMapInsetMeasurement("zoom", origin.ref, control.ref, report);

    measurement.measure();
    measurement.measure();
    origin.callbacks[1]!(21, 43, 473, 379);
    control.callbacks[0]!(33, 322, 40, 88);
    origin.callbacks[0]!(319, 81, 717, 379);

    expect(control.callbacks).toHaveLength(1);
    expect(report).toHaveBeenCalledExactlyOnceWith("zoom", {
      x: 12,
      y: 279,
      width: 40,
      height: 88,
    });
  });

  it("collects independent names regardless of report order and control count", () => {
    const origin = measurable();
    const tools = measurable();
    const zoom = measurable();
    const extra = measurable();
    const collected = collector();

    const toolsMeasurement = createMapInsetMeasurement(
      "tools",
      origin.ref,
      tools.ref,
      collected.report,
    );

    const zoomMeasurement = createMapInsetMeasurement(
      "zoom",
      origin.ref,
      zoom.ref,
      collected.report,
    );

    const extraMeasurement = createMapInsetMeasurement(
      "extra",
      origin.ref,
      extra.ref,
      collected.report,
    );

    toolsMeasurement.measure();
    zoomMeasurement.measure();
    extraMeasurement.measure();
    origin.callbacks[2]!(100, 60, 607, 799);
    origin.callbacks[1]!(100, 60, 607, 799);
    origin.callbacks[0]!(100, 60, 607, 799);
    zoom.callbacks[0]!(112, 759, 40, 88);
    extra.callbacks[0]!(180, 100, 63, 29);
    tools.callbacks[0]!(655, 72, 40, 232);
    collected.report("extra", null);

    expect([...collected.insets]).toEqual([
      ["zoom", { x: 12, y: 699, width: 40, height: 88 }],
      ["tools", { x: 555, y: 12, width: 40, height: 232 }],
    ]);
  });

  it("does not republish a removed control from an outstanding callback", () => {
    const origin = measurable();
    const control = measurable();
    const collected = collector();

    const measurement = createMapInsetMeasurement(
      "tools",
      origin.ref,
      control.ref,
      collected.report,
    );

    measurement.measure();
    origin.callbacks[0]!(100, 60, 607, 799);
    control.callbacks[0]!(655, 72, 40, 232);
    measurement.measure();
    origin.callbacks[1]!(100, 60, 607, 799);
    measurement.cancel();
    collected.report("tools", null);
    control.callbacks[1]!(655, 72, 40, 232);

    expect(collected.insets.size).toBe(0);
  });

  it("keeps state identity on repeated measurements and absent removals", () => {
    const origin = measurable();
    const control = measurable();
    const collected = collector();

    const measurement = createMapInsetMeasurement(
      "tools",
      origin.ref,
      control.ref,
      collected.report,
    );

    measurement.measure();
    origin.callbacks[0]!(319.25, 81.5, 717, 379);
    control.callbacks[0]!(984.5, 93.75, 40.25, 232.5);
    const first = collected.insets;
    measurement.measure();
    origin.callbacks[1]!(319.25, 81.5, 717, 379);
    control.callbacks[1]!(984.5, 93.75, 40.25, 232.5);

    expect(collected.insets).toBe(first);
    collected.report("absent", null);
    expect(collected.insets).toBe(first);
  });

  it.each([
    [985.5, 93.75, 40.25, 232.5],
    [984.5, 94.75, 40.25, 232.5],
    [984.5, 93.75, 41.25, 232.5],
    [984.5, 93.75, 40.25, 233.5],
  ])("publishes changed bounds (%s, %s, %s, %s)", (left, top, width, height) => {
    const origin = measurable();
    const control = measurable();
    const collected = collector();

    const measurement = createMapInsetMeasurement(
      "tools",
      origin.ref,
      control.ref,
      collected.report,
    );

    measurement.measure();
    origin.callbacks[0]!(319.25, 81.5, 717, 379);
    control.callbacks[0]!(984.5, 93.75, 40.25, 232.5);
    const first = collected.insets;
    measurement.measure();
    origin.callbacks[1]!(319.25, 81.5, 717, 379);
    control.callbacks[1]!(left, top, width, height);

    expect(collected.insets).not.toBe(first);
  });
});
