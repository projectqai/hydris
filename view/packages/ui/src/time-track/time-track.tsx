import { createContext, type RefObject, use, useEffect, useMemo, useRef, useState } from "react";
import {
  type LayoutChangeEvent,
  Platform,
  StyleSheet,
  Text,
  useWindowDimensions,
  View,
} from "react-native";
import { Gesture, GestureDetector, type GestureType } from "react-native-gesture-handler";
import Animated, {
  type SharedValue,
  useAnimatedReaction,
  useAnimatedStyle,
  useDerivedValue,
  useFrameCallback,
  useSharedValue,
} from "react-native-reanimated";
import { scheduleOnRN } from "react-native-worklets";

import { type TimeTick, timeTicks } from "../lib/time-ticks";
import {
  drawnWidth,
  drawnWindow,
  insetWindow,
  keptDrawnWindow,
  msPerPx,
  pxAt,
  snapPx,
  type TimeWindow,
  type TimeWindowLimits,
} from "../lib/time-window";
import { cn } from "../lib/utils";
import { GlyphsCanvas, SpansCanvas } from "./time-track-canvas";
import { type TimeTrackHandlers, useTimeTrackInput } from "./time-track-input";
import type {
  TimeTrackGlyph,
  TimeTrackLayer,
  TimeTrackLine,
  TimeTrackSpanRow,
} from "./time-track-paint";

export type { TimeTrackCommit } from "./time-track-input";
export type {
  TimeTrackGlyph,
  TimeTrackGlyphFigure,
  TimeTrackLayer,
  TimeTrackLine,
  TimeTrackPaint,
  TimeTrackSpan,
  TimeTrackSpanRow,
} from "./time-track-paint";

type TimeTrackContextValue = {
  window: TimeWindow;
  ticks: readonly TimeTick[];
  width: number;
  pixelRatio: number;
  /** leaves `window` while a zoom or the following clock moves it */
  shown: SharedValue<TimeWindow>;
  line: SharedValue<number | null>;
  contentTop: SharedValue<number>;
  twoFingersDown: SharedValue<boolean>;
  pinchRef: RefObject<GestureType | undefined>;
};

const TimeTrackContext = createContext<TimeTrackContextValue | null>(null);

export function useTimeTrack() {
  const context = use(TimeTrackContext);

  if (!context) throw new Error("useTimeTrack must be used within a TimeTrack");

  return context;
}

/**
 * Lets a list scroll inside the track. On Android its native gesture runs alongside the track's
 * pinch, since a scroll view that takes the touch cancels every other gesture there. The list holds
 * still while two fingers are down. The web gets no gesture.
 */
export function useTimeTrackScroll() {
  const { pinchRef, twoFingersDown } = useTimeTrack();
  const [held, setHeld] = useState(false);

  const gesture = useMemo(
    () =>
      Platform.OS === "web" ? null : Gesture.Native().simultaneousWithExternalGesture(pinchRef),
    [pinchRef],
  );

  useAnimatedReaction(
    () => twoFingersDown.get(),
    (now, before) => {
      if (now !== before) scheduleOnRN(setHeld, now);
    },
  );

  return { gesture, scrollEnabled: !held };
}

const LABEL_INSET_PX = 3;
const PLAYHEAD_PX = 2;

// Shifts by whole device pixels only, so the content moves a few times a second, not every frame.
function followed(settled: TimeWindow, width: number, pixelRatio: number, now: number) {
  "worklet";

  const perPx = msPerPx(settled, width);
  const px = Math.floor(((now - settled.to) / perPx) * pixelRatio) / pixelRatio;
  const shift = px * perPx;

  return { from: settled.from + shift, to: settled.to + shift };
}

function shownPx(shown: TimeWindow, width: number, pixelRatio: number, at: number) {
  "worklet";

  return snapPx(pxAt(shown, width, at), pixelRatio);
}

type TimeTrackProps = TimeTrackHandlers & {
  window: TimeWindow;
  /**
   * px at the start that something drawn over the track covers, such as row names. The window
   * shows right of them, so even its first instant is in the clear, and zooms and pans keep it so.
   */
  startInsetPx?: number;
  /** the window ends now and moves with the clock */
  follow?: boolean;
  /** a drag's own instant overrides it while the drag lasts */
  value?: SharedValue<number | null>;
  /** shown instead of `window` while set */
  preview?: SharedValue<TimeWindow | null>;
  /** read only when the window changes */
  limits?: () => TimeWindowLimits;
  /** how far an arrow key moves the playhead, ms */
  step?: number;
  /** where Home goes */
  min?: number;
  valueNow?: number;
  valueText?: string;
  accessibilityLabel?: string;
  className?: string;
  testID?: string;
  children?: React.ReactNode;
};

/**
 * The content draws once per change of the content or the window. A zoom or the following clock
 * moves the drawing on the UI thread, and the playhead moves without a render. With `onCommit` it
 * is a slider over time.
 */
export function TimeTrack({
  window: { from, to },
  startInsetPx = 0,
  follow = false,
  value,
  preview,
  limits,
  step,
  min,
  valueNow,
  valueText,
  accessibilityLabel,
  className,
  testID,
  children,
  ...handlers
}: TimeTrackProps) {
  const pixelRatio = useWindowDimensions().scale;
  const [width, setWidth] = useState(0);
  const insetPx = width > startInsetPx ? startInsetPx : 0;

  // everything drawn and every gesture works in this, the window with the time under the inset
  const window = useMemo(
    () => insetWindow({ from, to }, width, insetPx),
    [from, to, width, insetPx],
  );

  const root = useRef<View>(null);
  const slider = useRef<View>(null);
  const pinchRef = useRef<GestureType | undefined>(undefined);
  const trackWidth = useSharedValue(0);
  const inset = useSharedValue(0);
  const settled = useSharedValue(window);
  const shown = useSharedValue(window);
  const contentTop = useSharedValue(0);
  const zoomLimits = useSharedValue<TimeWindowLimits | null>(null);
  const zooming = useSharedValue(false);
  const twoFingersDown = useSharedValue(false);
  const pressing = useSharedValue(false);
  const scrubAt = useSharedValue<number | null>(null);
  const line = useDerivedValue(() => scrubAt.get() ?? value?.get() ?? null);

  // read by the frame callback, which can run once more after it is switched off
  const followsNow = useSharedValue(false);

  const following = useFrameCallback(() => {
    if (!followsNow.get() || zooming.get() || pressing.get() || preview?.get()) return;

    const next = followed(settled.get(), trackWidth.get(), pixelRatio, Date.now());

    if (next.from !== shown.get().from) shown.set(next);
  }, false);

  useAnimatedReaction(
    () => preview?.get() ?? null,
    (next) => {
      if (next) shown.set(insetWindow(next, trackWidth.get(), inset.get()));
    },
  );

  useEffect(() => {
    settled.set(window);
    inset.set(insetPx);
    zoomLimits.set(limits?.() ?? null);
    followsNow.set(follow && width > 0);

    // a window committed during a preview is older than what the preview shows
    if (zooming.get() || preview?.get()) return;

    shown.set(follow && width > 0 ? followed(window, width, pixelRatio, Date.now()) : window);
  }, [
    window,
    insetPx,
    follow,
    width,
    pixelRatio,
    limits,
    settled,
    inset,
    shown,
    zoomLimits,
    zooming,
    followsNow,
    preview,
  ]);

  useEffect(() => {
    following.setActive(follow && width > 0);

    return () => following.setActive(false);
  }, [follow, width, following]);

  const input = useTimeTrackInput(
    root,
    {
      shown,
      line,
      width: trackWidth,
      inset,
      contentTop,
      limits: zoomLimits,
      zooming,
      twoFingersDown,
      pressing,
      scrubAt,
      pinchRef,
      step,
      min,
    },
    handlers,
  );

  // past the edges too, so a pan shows lines and labels that are already there
  const ticks = useMemo(() => timeTicks(drawnWindow(window), drawnWidth(width)), [window, width]);

  const context = useMemo(
    () => ({ window, ticks, width, pixelRatio, shown, line, contentTop, twoFingersDown, pinchRef }),
    [window, ticks, width, pixelRatio, shown, line, contentTop, twoFingersDown],
  );

  const onLayout = (event: LayoutChangeEvent) => {
    const measured = event.nativeEvent.layout.width;
    trackWidth.set(measured);
    setWidth(measured);
  };

  const interactive = handlers.onCommit !== undefined;

  // The slider lies over the track, which takes no focus itself, so a press focuses the slider. A
  // press in a control inside the track (a list of its rows) leaves focus to that control.
  useEffect(() => {
    const el = root.current;

    if (!interactive || Platform.OS !== "web" || !(el instanceof HTMLElement)) return;

    const onMouseDown = (event: MouseEvent) => {
      const control = event.target instanceof Element ? event.target.closest("[tabindex]") : null;

      if (event.button !== 0 || (control && el.contains(control))) return;

      event.preventDefault();
      slider.current?.focus();
    };

    el.addEventListener("mousedown", onMouseDown);

    return () => el.removeEventListener("mousedown", onMouseDown);
  }, [interactive]);

  const arrowKey = useRef(input.onArrowKey);
  arrowKey.current = input.onArrowKey;

  // Left and Right step the playhead from a control inside the track too, such as its rows
  useEffect(() => {
    const el = root.current;

    if (!interactive || Platform.OS !== "web" || !(el instanceof HTMLElement)) return;

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.target === slider.current) return;

      if (arrowKey.current(event.key)) event.preventDefault();
    };

    el.addEventListener("keydown", onKeyDown);

    return () => el.removeEventListener("keydown", onKeyDown);
  }, [interactive]);

  const togglePlay = useRef(handlers.onTogglePlay);
  togglePlay.current = handlers.onTogglePlay;

  // The gesture library turns Enter and Space on the track into a press at the slider, which a
  // slider has no use for. Both stop here, and Space plays and pauses.
  useEffect(() => {
    const el = slider.current;

    if (!interactive || Platform.OS !== "web" || !(el instanceof HTMLElement)) return;

    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key !== "Enter" && event.key !== " ") return;

      event.preventDefault();
      event.stopPropagation();

      if (event.key === " ") togglePlay.current?.();
    };

    el.addEventListener("keydown", onKeyDown);

    return () => el.removeEventListener("keydown", onKeyDown);
  }, [interactive]);

  const track = (
    <View
      ref={root}
      onLayout={onLayout}
      collapsable={false}
      testID={testID}
      className={cn("relative overflow-hidden", className)}
    >
      {children}
    </View>
  );

  if (!interactive) return <TimeTrackContext value={context}>{track}</TimeTrackContext>;

  return (
    <TimeTrackContext value={context}>
      <GestureDetector gesture={input.gesture}>
        <View
          ref={root}
          onLayout={onLayout}
          collapsable={false}
          testID={testID}
          className={cn("relative cursor-pointer overflow-hidden", className)}
        >
          {/* over the track rather than around it, so controls in the track are not inside it */}
          <View
            ref={slider}
            focusable
            accessibilityRole="adjustable"
            accessibilityLabel={accessibilityLabel}
            aria-valuemin={min}
            aria-valuemax={to}
            aria-valuenow={valueNow}
            aria-valuetext={valueText}
            // React Native has no keyboard events on a view. React Native Web adds them.
            // @ts-expect-error onKeyDown is a React Native Web prop
            onKeyDown={input.onKeyDown}
            accessibilityActions={
              Platform.OS === "web" ? undefined : [{ name: "increment" }, { name: "decrement" }]
            }
            onAccessibilityAction={input.onAccessibilityAction}
            className="web:focus-visible:ring-2 web:focus-visible:ring-inset web:focus-visible:ring-foreground/30 pointer-events-none absolute inset-0 z-10 outline-none"
          />
          {children}
        </View>
      </GestureDetector>
    </TimeTrackContext>
  );
}

function AxisLabel({ tick, className }: { tick: TimeTick; className?: string }) {
  const { shown, width, pixelRatio } = useTimeTrack();

  const style = useAnimatedStyle(() => ({
    transform: [{ translateX: shownPx(shown.get(), width, pixelRatio, tick.at) + LABEL_INSET_PX }],
  }));

  return (
    <Animated.View style={[styles.label, style]}>
      <Text className={cn("text-9 text-muted-foreground font-mono leading-3", className)}>
        {tick.label}
      </Text>
    </Animated.View>
  );
}

export function TimeTrackAxis({ className }: { className?: string }) {
  const { ticks } = useTimeTrack();

  return (
    <View pointerEvents="none" className="h-3 shrink-0 overflow-hidden">
      {ticks.map((tick) => (
        <AxisLabel key={tick.at} tick={tick} className={className} />
      ))}
    </View>
  );
}

const ContentSizeContext = createContext({ width: 0, height: 0 });

export function TimeTrackContent({
  className,
  children,
  onLayout,
}: {
  className?: string;
  children?: React.ReactNode;
  onLayout?: (event: LayoutChangeEvent) => void;
}) {
  const { contentTop } = useTimeTrack();
  const [size, setSize] = useState({ width: 0, height: 0 });

  const measure = (event: LayoutChangeEvent) => {
    const { y, width, height } = event.nativeEvent.layout;
    contentTop.set(y);
    setSize({ width, height });
    onLayout?.(event);
  };

  return (
    <View
      onLayout={measure}
      pointerEvents="box-none"
      className={cn("relative min-h-2 flex-1 overflow-hidden", className)}
    >
      <ContentSizeContext value={size}>{children}</ContentSizeContext>
    </View>
  );
}

function GridLine({ at, className }: { at: number; className?: string }) {
  const { shown, width, pixelRatio } = useTimeTrack();
  // one whole device pixel or more, so the line is sharp at any pixel ratio
  const lineWidth = Math.max(1, Math.round(pixelRatio)) / pixelRatio;

  const style = useAnimatedStyle(() => ({
    transform: [{ translateX: shownPx(shown.get(), width, pixelRatio, at) }],
  }));

  return (
    <Animated.View style={[styles.gridLine, { width: lineWidth }, style]}>
      <View className={cn("bg-border flex-1", className)} />
    </Animated.View>
  );
}

export function TimeTrackGrid({ className }: { className?: string }) {
  const { ticks } = useTimeTrack();

  return (
    <View pointerEvents="none" style={StyleSheet.absoluteFill}>
      {ticks.map((tick) => (
        <GridLine key={tick.at} at={tick.at} className={className} />
      ))}
    </View>
  );
}

/**
 * A row of the content with its own height, such as one of a scrolling list. Spans and glyphs in it
 * draw in its box.
 */
export function TimeTrackRow({
  className,
  children,
}: {
  className?: string;
  children?: React.ReactNode;
}) {
  const [size, setSize] = useState({ width: 0, height: 0 });

  const measure = (event: LayoutChangeEvent) => {
    const { width, height } = event.nativeEvent.layout;
    setSize({ width, height });
  };

  return (
    <View
      onLayout={measure}
      pointerEvents="box-none"
      className={cn("relative overflow-hidden", className)}
    >
      <ContentSizeContext value={size}>{children}</ContentSizeContext>
    </View>
  );
}

const NO_LINES: readonly TimeTrackLine[] = [];
const NO_ROWS: readonly TimeTrackSpanRow[] = [];

export function TimeTrackSpans({
  layers,
  rows = NO_ROWS,
  lines = NO_LINES,
  scrollY,
}: {
  layers: readonly TimeTrackLayer[];
  /** drawn over the layers, each row kept until its layers change */
  rows?: readonly TimeTrackSpanRow[];
  lines?: readonly TimeTrackLine[];
  /** the scroll offset of a list under the spans, whose tops count from the list's top */
  scrollY?: SharedValue<number>;
}) {
  const { window, shown, pixelRatio } = useTimeTrack();
  const { width, height } = use(ContentSizeContext);
  const [kept, setKept] = useState(() => drawnWindow(window));
  const drawn = keptDrawnWindow(kept, window);

  if (drawn !== kept) setKept(drawn);

  if (!(width > 0) || !(height > 0)) return null;

  return (
    <SpansCanvas
      layers={layers}
      rows={rows}
      lines={lines}
      window={drawn}
      shown={shown}
      width={drawnWidth(width)}
      height={height}
      pixelRatio={pixelRatio}
      trackWidth={width}
      scrollY={scrollY}
    />
  );
}

export function TimeTrackIndicator({ className }: { className?: string }) {
  const { line, shown, width, pixelRatio } = useTimeTrack();

  const style = useAnimatedStyle(() => {
    const at = line.get();
    const x = at === null ? width : shownPx(shown.get(), width, pixelRatio, at);

    return { transform: [{ translateX: Math.min(width, Math.max(0, x)) }] };
  });

  return (
    <Animated.View pointerEvents="none" style={[StyleSheet.absoluteFill, style]}>
      <View className={cn("bg-background/40 flex-1", className)} />
    </Animated.View>
  );
}

export function TimeTrackGlyphs({ glyphs }: { glyphs: readonly TimeTrackGlyph[] }) {
  const { shown, pixelRatio } = useTimeTrack();
  const { width, height } = use(ContentSizeContext);

  if (!(width > 0) || !(height > 0)) return null;

  return (
    <GlyphsCanvas
      glyphs={glyphs}
      shown={shown}
      width={width}
      height={height}
      pixelRatio={pixelRatio}
    />
  );
}

export function TimeTrackPlayhead({ className }: { className?: string }) {
  const { line, shown, width, pixelRatio } = useTimeTrack();

  const style = useAnimatedStyle(() => {
    const at = line.get();
    const x = at === null ? 0 : shownPx(shown.get(), width, pixelRatio, at);

    return {
      opacity: at === null ? 0 : 1,
      transform: [{ translateX: x - PLAYHEAD_PX / 2 }],
    };
  });

  return (
    <Animated.View pointerEvents="none" style={[styles.playhead, style]}>
      <View className={cn("bg-timeline-accent flex-1", className)} />
    </Animated.View>
  );
}

export function TimeTrackLiveEdge({ className }: { className?: string }) {
  return (
    <View
      pointerEvents="none"
      className={cn("bg-green absolute top-0 right-0 bottom-0 w-0.5", className)}
    />
  );
}

const styles = StyleSheet.create({
  label: { position: "absolute", left: 0, top: 0 },
  gridLine: { position: "absolute", left: 0, top: 0, bottom: 0 },
  playhead: { position: "absolute", left: 0, top: 0, bottom: 0, width: PLAYHEAD_PX },
});
