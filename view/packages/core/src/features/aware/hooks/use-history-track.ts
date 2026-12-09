import { msPerPx, type TimeWindow } from "@hydris/ui/lib/time-window";
import type { TimeTrackCommit } from "@hydris/ui/time-track";
import { format } from "date-fns";
import { useEffect } from "react";
import { useSharedValue } from "react-native-reanimated";

import { useEntityStore } from "../store/entity-store";
import { lineAt, rangeLimits, useHistoryStore } from "../store/history-store";
import { useSelectionStore } from "../store/selection-store";
import { focusEntity } from "../utils/focus-entity";
import { instantTarget, type TimelinePress, type TimelineTarget } from "../utils/history-scene";

type RowPress = (
  window: TimeWindow,
  press: { at: number; x: number; y: number; msPerPx: number; now: number },
) => TimelinePress;

export function pressName({ rowId, toggleDetectorId }: TimelinePress) {
  if (toggleDetectorId) useHistoryStore.getState().toggleDetector(toggleDetectorId);

  if (rowId) focusEntity(rowId);
}

function go(target: TimelineTarget) {
  const history = useHistoryStore.getState();

  if (target.kind === "instant") history.seek(target.at);
  else if (history.anchor !== null) history.goLive();
}

export function useHistoryLine() {
  const line = useSharedValue<number | null>(null);

  useEffect(() => {
    let shown: number | null | undefined;

    const sync = () => {
      const at = lineAt();

      if (at === shown) return;

      shown = at;
      line.set(at);
    };

    sync();
    const stopHistory = useHistoryStore.subscribe(sync);
    const stopEntities = useEntityStore.subscribe(sync);

    return () => {
      stopHistory();
      stopEntities();
    };
  }, [line]);

  return line;
}

/** To the second, so assistive technology hears it without a render every frame. */
function useServedSecond() {
  return useEntityStore((s) =>
    s.historyAt === null ? null : Math.floor(s.historyAt / 1000) * 1000,
  );
}

export function useHistoryTrack(width: number, pressRow?: RowPress) {
  const from = useHistoryStore((s) => s.start);
  const to = useHistoryStore((s) => s.end);
  const recordedFrom = useHistoryStore((s) => s.min);
  const bucketMs = useHistoryStore((s) => s.bucketMs);
  const follows = useHistoryStore((s) => s.follows);
  const select = useSelectionStore((s) => s.select);
  const served = useServedSecond();
  const line = useHistoryLine();
  const window = { from, to };

  useEffect(
    () => () => {
      // a drag cut short by the timeline going away ends with it
      useHistoryStore.getState().setDragging(false);
    },
    [],
  );

  const target = (at: number) => instantTarget(window, msPerPx(window, width), at, Date.now());

  const press = ({ at, point }: TimeTrackCommit): TimelinePress => {
    if (!point || !pressRow) {
      return { target: target(at), rowId: null, rowKey: null, toggleDetectorId: null, pick: null };
    }

    return pressRow(window, {
      at,
      x: point.x,
      y: point.y,
      msPerPx: msPerPx(window, width),
      now: Date.now(),
    });
  };

  return {
    window,
    follow: follows,
    value: line,
    limits: rangeLimits,
    step: bucketMs,
    min: recordedFrom ?? undefined,
    valueNow: served ?? to,
    valueText: served === null ? "live" : format(served, "yyyy-MM-dd HH:mm:ss"),
    accessibilityLabel: "History",
    onScrubStart: (start: TimeTrackCommit) => {
      // the timeline holds still under the pointer until the operator releases it
      useHistoryStore.getState().setDragging(true);
      const { rowId, pick } = press(start);

      if (rowId) select(rowId);
      else if (pick) useHistoryStore.getState().selectNewestIn(pick);
    },
    onScrub: (at: number) => go(target(at)),
    onScrubEnd: () => useHistoryStore.getState().setDragging(false),
    onCommit: (chosen: TimeTrackCommit) => {
      const pressed = press(chosen);

      if (pressed.toggleDetectorId || !pressed.target) {
        pressName(pressed);

        return;
      }

      if (pressed.rowId) select(pressed.rowId);
      else if (pressed.pick) useHistoryStore.getState().selectNewestIn(pressed.pick);

      go(pressed.target);
    },
    onLive: () => go({ kind: "live" }),
    onTogglePlay: () => useHistoryStore.getState().togglePlay(),
    onWindowChange: (next: TimeWindow) => useHistoryStore.getState().setRange(next),
  };
}
