import { useThemeColors } from "@hydris/ui/lib/theme";
import {
  instantAtPx,
  msPerPx,
  panWindow,
  pxAt,
  type TimeWindow,
  wheelDeltaPx,
  wheelZoomFactor,
  zoomWindow,
} from "@hydris/ui/lib/time-window";
import { cn } from "@hydris/ui/lib/utils";
import {
  TimeTrack,
  TimeTrackContent,
  TimeTrackGlyphs,
  TimeTrackPlayhead,
  TimeTrackRow,
  TimeTrackSpans,
} from "@hydris/ui/time-track";
import { HistoryEventKind } from "@projectqai/proto/history";
import { ChevronLeft, ChevronRight } from "lucide-react-native";
import { type RefObject, useEffect, useRef, useState } from "react";
import type { LayoutChangeEvent } from "react-native";
import { Platform, StyleSheet, View } from "react-native";
import { Gesture, GestureDetector, PointerType } from "react-native-gesture-handler";
import Animated, {
  type SharedValue,
  useAnimatedStyle,
  useSharedValue,
} from "react-native-reanimated";
import type { EdgeInsets } from "react-native-safe-area-context";
import { scheduleOnRN } from "react-native-worklets";

import { useHistoryLine } from "../../hooks/use-history-track";
import {
  fittedWindow,
  type HistoryOverview as Overview,
  rangeLimits,
  useHistoryStore,
} from "../../store/history-store";
import { paintedGlyphs, paintedLayers } from "../../utils/history-paints";
import { histogramContent } from "../../utils/history-scene";

const HANDLE_PX = 10;
const MIN_BOX_PX = 2 * HANDLE_PX + 4;

const GRAB_REACH_PX = { touch: 22, mouse: 12 };

// the strip shows what stands out over the whole recording; tracks come and go too often
const GLYPHS = new Set([
  HistoryEventKind.HistoryEventKindAlert,
  HistoryEventKind.HistoryEventKindSensor,
]);

const WHEEL_SETTLE_MS = 150;

const IS_WEB = Platform.OS === "web";

type Grip = "move" | "from" | "to";

type BoxDrag = { grip: Grip; startPx: number; from: number; to: number; boxAtPress: TimeWindow };

const STYLES = StyleSheet.create({
  box: { position: "absolute", top: 0, bottom: 0 },
  from: { position: "absolute", top: 0, bottom: 0, left: 0, width: HANDLE_PX },
  to: { position: "absolute", top: 0, bottom: 0, right: 0, width: HANDLE_PX },
});

function BoxHandle({
  side,
  held,
  live,
}: {
  side: "from" | "to";
  held: SharedValue<Grip | null>;
  live: boolean;
}) {
  const colors = useThemeColors();
  const Chevron = side === "from" ? ChevronLeft : ChevronRight;
  const style = useAnimatedStyle(() => ({ opacity: held.get() === side ? 1 : 0.75 }));

  return (
    <Animated.View style={[STYLES[side], style]}>
      <View
        className={cn(
          "web:cursor-ew-resize flex-1 items-center justify-center",
          side === "from" ? "rounded-l-sm" : "rounded-r-sm",
          live ? "bg-active-green" : "bg-foreground",
        )}
      >
        <Chevron size={10} strokeWidth={3} color={colors.background} />
      </View>
    </Animated.View>
  );
}

function stripWindow(overview: Overview, end: number) {
  return { from: overview.from, to: Math.max(overview.to, end) };
}

type WheelActions = {
  zoomBoxAt: (from: TimeWindow, px: number, factor: number) => void;
  previewBox: (window: TimeWindow) => void;
  settle: () => void;
  shownBox: () => TimeWindow;
  boxHeld: () => boolean;
};

function useOverviewWheel(
  root: RefObject<View | null>,
  stripWidth: RefObject<number>,
  actions: WheelActions,
) {
  const latest = useRef(actions);

  useEffect(() => {
    latest.current = actions;
  });

  useEffect(() => {
    const el = root.current;

    if (!IS_WEB || !(el instanceof HTMLElement)) return;

    let zoom = 1;
    let zoomX = 0;
    let pending = 0;
    let frame = 0;
    let settleTimer: ReturnType<typeof setTimeout> | undefined;

    const apply = () => {
      frame = 0;
      const factor = zoom;
      const dx = pending;
      zoom = 1;
      pending = 0;

      const act = latest.current;

      if (act.boxHeld()) return;

      const left = el.getBoundingClientRect().left;

      if (factor !== 1) act.zoomBoxAt(act.shownBox(), zoomX - left, factor);

      const { overview: shown, end: shownEnd } = useHistoryStore.getState();

      if (dx !== 0 && shown && stripWidth.current > 0) {
        const deltaMs = dx * msPerPx(stripWindow(shown, shownEnd), stripWidth.current);
        act.previewBox(panWindow(act.shownBox(), deltaMs, rangeLimits().bounds));
      }

      clearTimeout(settleTimer);
      settleTimer = setTimeout(() => {
        if (!latest.current.boxHeld()) latest.current.settle();
      }, WHEEL_SETTLE_MS);
    };

    const onWheel = (e: WheelEvent) => {
      if (latest.current.boxHeld()) return;

      // a trackpad pinch arrives as a wheel event with ctrlKey set
      if (e.ctrlKey) {
        e.preventDefault();
        zoom *= wheelZoomFactor(e.deltaY, e.deltaMode);
        zoomX = e.clientX;
      } else {
        if (Math.abs(e.deltaX) <= Math.abs(e.deltaY)) return;

        // a sideways scroll must not become the browser's back or forward swipe
        e.preventDefault();
        pending += wheelDeltaPx(e.deltaX, e.deltaMode);
      }

      if (!frame) frame = requestAnimationFrame(apply);
    };

    el.addEventListener("wheel", onWheel, { passive: false });

    return () => {
      el.removeEventListener("wheel", onWheel);
      cancelAnimationFrame(frame);
      clearTimeout(settleTimer);
    };
  }, [root, stripWidth]);
}

/**
 * The whole recording, with a box over what the timeline below shows. Drag the box to pan, drag its
 * edges to zoom, press beside it to centre it there. A box at the right edge follows now.
 */
export function HistoryOverview({
  insets,
  preview,
}: {
  insets: EdgeInsets;
  preview: SharedValue<TimeWindow | null>;
}) {
  const overview = useHistoryStore((s) => s.overview);
  const recordedFrom = useHistoryStore((s) => s.min);
  const start = useHistoryStore((s) => s.start);
  const end = useHistoryStore((s) => s.end);
  const follows = useHistoryStore((s) => s.range === null || s.range.end === null);
  const show = useHistoryStore((s) => s.show);
  const colors = useThemeColors();
  const [size, setSize] = useState({ width: 0, height: 0 });
  const root = useRef<View>(null);
  const drag = useRef<BoxDrag | null>(null);
  const uncommittedBox = useRef<TimeWindow | null>(null);
  const pinchFrom = useRef<{ window: TimeWindow; px: number } | null>(null);
  const line = useHistoryLine();

  useEffect(() => show("overview"), [show]);

  const held = useSharedValue<Grip | null>(null);
  // the gesture keeps the handlers it was first given on web, so they read the width from here
  const stripWidth = useRef(0);

  const committed = useSharedValue<TimeWindow>({ from: start, to: end });

  useEffect(() => {
    const st = useHistoryStore.getState();

    // a render begun before a commit can finish after it
    if (st.start === start && st.end === end) committed.set({ from: start, to: end });
  }, [start, end, committed]);

  const previewBox = (window: TimeWindow) => {
    preview.set(fittedWindow(window));
    uncommittedBox.current = window;
  };

  const settle = () => {
    const moved = uncommittedBox.current;
    uncommittedBox.current = null;

    if (!moved) return;

    useHistoryStore.getState().setRange(moved);
    const st = useHistoryStore.getState();
    committed.set({ from: st.start, to: st.end });
    preview.set(null);
  };

  const shownBox = () => {
    const st = useHistoryStore.getState();

    return preview.get() ?? { from: st.start, to: st.end };
  };

  const zoomBoxAt = (from: TimeWindow, px: number, factor: number) => {
    const { overview: shown, end: shownEnd } = useHistoryStore.getState();

    if (!shown || !(stripWidth.current > 0)) return;

    const at = instantAtPx(stripWindow(shown, shownEnd), stripWidth.current, px);
    previewBox(zoomWindow(from, at, factor, rangeLimits()));
  };

  const onLayout = (event: LayoutChangeEvent) => {
    const { width, height } = event.nativeEvent.layout;
    stripWidth.current = width;
    setSize({ width, height });
  };

  const grab = (px: number, mouse: boolean) => {
    const st = useHistoryStore.getState();
    const width = stripWidth.current;

    if (!st.overview || !(width > 0)) return;

    const strip = stripWindow(st.overview, st.end);
    const left = pxAt(strip, width, st.start);
    const right = Math.max(left + MIN_BOX_PX, pxAt(strip, width, st.end));
    const boxAtPress = { from: st.start, to: st.end };
    let window = boxAtPress;

    const toFrom = Math.abs(px - (left + HANDLE_PX / 2));
    const toTo = Math.abs(px - (right - HANDLE_PX / 2));

    // the nearer handle, so a narrow box keeps both
    if (Math.min(toFrom, toTo) <= GRAB_REACH_PX[mouse ? "mouse" : "touch"]) {
      const grip = toFrom <= toTo ? "from" : "to";
      drag.current = { grip, startPx: px, ...window, boxAtPress };
      held.set(grip);

      return;
    }

    const beside = px < left || px > right;

    if (beside) {
      const centre = instantAtPx(strip, width, px);
      const half = (st.end - st.start) / 2;
      window = { from: centre - half, to: centre + half };
    }

    drag.current = { grip: "move", startPx: px, ...window, boxAtPress };

    if (beside) previewBox(window);
  };

  const cancelPress = () => {
    const pressed = drag.current;
    drag.current = null;
    held.set(null);

    if (pressed && uncommittedBox.current) previewBox(pressed.boxAtPress);

    return pressed?.boxAtPress ?? null;
  };

  const startPinch = (focalX: number) => {
    const boxAtPress = cancelPress();

    // the browser reports the focal point from the viewport's left, a phone from the view's
    const el = root.current;
    const left = IS_WEB && el instanceof HTMLElement ? el.getBoundingClientRect().left : 0;

    pinchFrom.current = { window: boxAtPress ?? shownBox(), px: focalX - left };
  };

  const pinchTo = (scale: number) => {
    const from = pinchFrom.current;

    if (from && scale > 0) zoomBoxAt(from.window, from.px, 1 / scale);
  };

  const endPinch = () => {
    if (!pinchFrom.current) return;

    pinchFrom.current = null;
    settle();
  };

  useOverviewWheel(root, stripWidth, {
    zoomBoxAt,
    previewBox,
    settle,
    shownBox,
    boxHeld: () => drag.current !== null || pinchFrom.current !== null,
  });

  const moveTo = (px: number) => {
    const held = drag.current;
    const { overview: shown, end: shownEnd } = useHistoryStore.getState();

    if (!held || !shown) return;

    const shift = (px - held.startPx) * msPerPx(stripWindow(shown, shownEnd), stripWidth.current);
    const { minSpan } = rangeLimits();

    if (held.grip === "move") previewBox({ from: held.from + shift, to: held.to + shift });
    else if (held.grip === "from")
      previewBox({ from: Math.min(held.from + shift, held.to - minSpan), to: held.to });
    else previewBox({ from: held.from, to: Math.max(held.to + shift, held.from + minSpan) });
  };

  const release = () => {
    const pressed = drag.current;
    drag.current = null;
    held.set(null);

    if (pressed) settle();
  };

  const pan = Gesture.Pan()
    .minDistance(0)
    .onBegin((event) => {
      scheduleOnRN(grab, event.x, event.pointerType === PointerType.MOUSE);
    })
    .onUpdate((event) => {
      scheduleOnRN(moveTo, event.x);
    })
    .onFinalize(() => {
      scheduleOnRN(release);
    });

  // read from onStart, once both fingers are down. Before that the focal point is one finger, or none.
  const pinch = Gesture.Pinch()
    .onStart((event) => {
      scheduleOnRN(startPinch, event.focalX);
    })
    .onUpdate((event) => {
      scheduleOnRN(pinchTo, event.scale);
    })
    .onFinalize(() => {
      scheduleOnRN(endPinch);
    });

  const gesture = Gesture.Simultaneous(pan, pinch);

  const strip = overview ? stripWindow(overview, end) : { from: start, to: end };

  const content = overview
    ? histogramContent(
        {
          window: strip,
          recordedFrom,
          bars: overview.bars,
          markers: overview.markers.filter((marker) => GLYPHS.has(marker.kind)),
        },
        overview.bucketMs,
        size.height,
      )
    : { layers: [], glyphs: [] };

  const layers = paintedLayers(content.layers, colors);
  const glyphs = paintedGlyphs(content.glyphs, colors);

  const boxStyle = useAnimatedStyle(() => {
    const shown = preview.get() ?? committed.get();
    const left = Math.max(0, pxAt(strip, size.width, shown.from));
    const right = Math.min(size.width, pxAt(strip, size.width, shown.to));
    const width = Math.max(MIN_BOX_PX, right - left);

    return { left: Math.min(left, size.width - width), width };
  });

  return (
    // the inset sits outside the gesture's view, so a press is read from the strip's own left edge
    <View className="shrink-0" style={{ paddingLeft: insets.left, paddingRight: insets.right }}>
      <GestureDetector gesture={gesture}>
        <View
          ref={root}
          collapsable={false}
          className="mx-1 mt-1 min-h-10 shrink-0 cursor-pointer"
          testID="history-overview"
        >
          <TimeTrack window={strip} value={line} className="flex-1">
            <TimeTrackRow className="h-3.5 shrink-0">
              <TimeTrackGlyphs glyphs={glyphs} />
            </TimeTrackRow>
            <TimeTrackContent onLayout={onLayout}>
              <TimeTrackSpans layers={layers} />
            </TimeTrackContent>
            <TimeTrackPlayhead />
          </TimeTrack>
          {overview && size.width > 0 && (
            <Animated.View
              pointerEvents="box-none"
              testID="history-overview-window"
              style={[STYLES.box, boxStyle]}
            >
              <View
                pointerEvents="box-none"
                className="border-foreground flex-1 rounded-sm border-y"
              >
                <View pointerEvents="none" className="bg-foreground/20 absolute inset-0" />
                <BoxHandle side="from" held={held} live={false} />
                <BoxHandle side="to" held={held} live={follows} />
              </View>
            </Animated.View>
          )}
        </View>
      </GestureDetector>
    </View>
  );
}
