import { type RefObject, useEffect, useRef, useState } from "react";
import type { AccessibilityActionEvent, NativeSyntheticEvent, View } from "react-native";
import { Platform } from "react-native";
import { Gesture, type GestureType } from "react-native-gesture-handler";
import { type SharedValue, useSharedValue } from "react-native-reanimated";
import { scheduleOnRN } from "react-native-worklets";

import { latestPerFrame } from "../lib/latest-per-frame";
import {
  clearWindow,
  insetWindow,
  instantAtPx,
  msPerPx,
  panWindow,
  type PinchStart,
  pinchWindow,
  type TimeWindow,
  type TimeWindowLimits,
  wheelDeltaPx,
  wheelZoomFactor,
  zoomWindow,
} from "../lib/time-window";

/** px from the content's top left, below the axis */
type TimeTrackPoint = { x: number; y: number };

/** `point` is set only for a tap */
export type TimeTrackCommit = { at: number; point: TimeTrackPoint | null };

export type TimeTrackHandlers = {
  /** a press became a drag. `from` is where it was pressed. */
  onScrubStart?: (from: TimeTrackCommit) => void;
  /** at most once a frame */
  onScrub?: (at: number) => void;
  onScrubEnd?: () => void;
  onCommit?: (commit: TimeTrackCommit) => void;
  /** the End key */
  onLive?: () => void;
  /** the Space key */
  onTogglePlay?: () => void;
  /** once a zoom or a pan settles */
  onWindowChange?: (window: TimeWindow) => void;
};

type InputState = {
  shown: SharedValue<TimeWindow>;
  line: SharedValue<number | null>;
  width: SharedValue<number>;
  /** px at the start of `shown` left of the window the handlers see, which `limits` bound */
  inset: SharedValue<number>;
  contentTop: SharedValue<number>;
  limits: SharedValue<TimeWindowLimits | null>;
  /** the gesture owns the window while it is set */
  zooming: SharedValue<boolean>;
  twoFingersDown: SharedValue<boolean>;
  /** the window holds still under a pointer that is down */
  pressing: SharedValue<boolean>;
  /** the line shows it before the drag's seeks are answered */
  scrubAt: SharedValue<number | null>;
  pinchRef: RefObject<GestureType | undefined>;
  step: number | undefined;
  min: number | undefined;
};

// how far (px) a pressed pointer moves before the press is a drag, since a resting finger jitters
const DRAG_SLOP_PX = 8;

const TAP_HOLD_MS = 60_000;

const WHEEL_SETTLE_MS = 150;

const IS_WEB = Platform.OS === "web";

const ARROW_STEPS = new Map<string, -1 | 1>([
  ["ArrowLeft", -1],
  ["ArrowRight", 1],
]);

const STEP_ACTIONS = new Map<string, -1 | 1>([
  ["decrement", -1],
  ["increment", 1],
]);

/** Moves the window right of the inset, which the limits are for, and shows it with the inset. */
function moveClear(
  shown: TimeWindow,
  width: number,
  insetPx: number,
  move: (clear: TimeWindow) => TimeWindow,
): TimeWindow {
  "worklet";

  return insetWindow(move(clearWindow(shown, width, insetPx)), width, insetPx);
}

export function useTimeTrackInput(
  root: RefObject<View | null>,
  state: InputState,
  handlers: TimeTrackHandlers,
) {
  const {
    shown,
    line,
    width,
    inset,
    contentTop,
    limits,
    zooming,
    twoFingersDown,
    pressing,
    scrubAt,
  } = state;

  // the gesture keeps the callbacks it was first given on web, so they read the newest from here
  const latest = useRef({ handlers, step: state.step, min: state.min });

  useEffect(() => {
    latest.current = { handlers, step: state.step, min: state.min };
  });

  // an instant pushed by a key or a scroll whose commit has not run. The next one adds to it.
  const pushedAt = useRef<number | null>(null);

  const [frames] = useState(() => ({
    scrubs: latestPerFrame((at: number) => latest.current.handlers.onScrub?.(at)),
    commits: latestPerFrame((commit: TimeTrackCommit) => {
      pushedAt.current = null;
      latest.current.handlers.onCommit?.(commit);
    }),
  }));

  useEffect(
    () => () => {
      frames.scrubs.cancel();
      frames.commits.cancel();
    },
    [frames],
  );

  const moveBy = (deltaMs: number) => {
    const at = (pushedAt.current ?? line.get() ?? shown.get().to) + deltaMs;
    pushedAt.current = at;
    frames.commits.push({ at, point: null });
  };

  const stepBy = (direction: -1 | 1) => {
    const { step } = latest.current;

    if (step !== undefined) moveBy(direction * step);
  };

  const goTo = (at: number) => {
    pushedAt.current = null;
    frames.commits.push({ at, point: null });
  };

  const live = () => {
    pushedAt.current = null;
    frames.commits.cancel();
    latest.current.handlers.onLive?.();
  };

  const onKeyDown = (event: NativeSyntheticEvent<{ key: string }>) => {
    const { key } = event.nativeEvent;
    const { min } = latest.current;
    const direction = ARROW_STEPS.get(key);

    if (direction !== undefined) stepBy(direction);
    else if (key === "Home" && min !== undefined) goTo(min);
    else if (key === "End") live();
    else return;

    event.preventDefault();
  };

  /** Steps for Left or Right and says whether it did. */
  const onArrowKey = (key: string) => {
    const direction = ARROW_STEPS.get(key);

    if (direction === undefined) return false;

    stepBy(direction);

    return true;
  };

  const onAccessibilityAction = (event: AccessibilityActionEvent) => {
    const direction = STEP_ACTIONS.get(event.nativeEvent.actionName);

    if (direction !== undefined) stepBy(direction);
  };

  // the gesture reports from the track's top, the content starts below the axis
  const pressAt = (at: number, x: number, y: number) => ({
    at,
    point: { x, y: y - contentTop.get() },
  });

  const scrubStart = (at: number, x: number, y: number) => {
    latest.current.handlers.onScrubStart?.(pressAt(at, x, y));
  };

  const scrubTo = (at: number) => frames.scrubs.push(at);

  // the line keeps the drag's instant until the owner has received it, so it never shows the
  // owner's older value while the JS thread catches up. A drag that began since keeps its own instant
  const scrubEnd = (endedAt: number) => {
    frames.scrubs.flush();
    latest.current.handlers.onScrubEnd?.();

    if (scrubAt.get() === endedAt) scrubAt.set(null);
  };

  const tap = (at: number, x: number, y: number) => {
    pushedAt.current = null;
    latest.current.handlers.onCommit?.(pressAt(at, x, y));
  };

  const clear = (next: TimeWindow) => clearWindow(next, width.get(), inset.get());

  const settled = (next: TimeWindow) => latest.current.handlers.onWindowChange?.(clear(next));

  // the browser reports a pinch's focal point from the viewport's left, a phone from the track's
  const trackLeft = useSharedValue(0);

  const measureLeft = () => {
    const el = root.current;

    if (IS_WEB && el instanceof HTMLElement) trackLeft.set(el.getBoundingClientRect().left);
  };

  const pressedAt = useSharedValue<TimeTrackPoint | null>(null);
  const tappedAt = useSharedValue<TimeTrackPoint | null>(null);
  const pinchStart = useSharedValue<PinchStart | null>(null);

  // a drag across seeks, a drag up or down is left to a list inside the track to scroll
  const scrub = Gesture.Pan()
    .activeOffsetX([-DRAG_SLOP_PX, DRAG_SLOP_PX])
    .failOffsetY([-DRAG_SLOP_PX, DRAG_SLOP_PX])
    .maxPointers(1)
    .onBegin((event) => {
      pressedAt.set({ x: event.x, y: event.y });
      pressing.set(true);
    })
    .onStart(() => {
      const pressed = pressedAt.get();

      if (!pressed) return;

      const from = instantAtPx(shown.get(), width.get(), pressed.x);
      scheduleOnRN(scrubStart, from, pressed.x, pressed.y);
    })
    .onUpdate((event) => {
      const at = instantAtPx(shown.get(), width.get(), event.x);
      scrubAt.set(at);
      scheduleOnRN(scrubTo, at);
    })
    .onFinalize(() => {
      pressedAt.set(null);
      pressing.set(false);
      const endedAt = scrubAt.get();

      if (endedAt !== null) scheduleOnRN(scrubEnd, endedAt);
    });

  const press = Gesture.Tap()
    .maxDistance(DRAG_SLOP_PX)
    // a press held still is a tap, a long one too
    .maxDuration(TAP_HOLD_MS)
    .onBegin((event) => tappedAt.set({ x: event.x, y: event.y }))
    // two fingers that lift without pinching are no tap
    .onTouchesDown((event) => {
      if (event.numberOfTouches > 1) tappedAt.set(null);
    })
    .onEnd((_, success) => {
      const pressed = tappedAt.get();

      if (!success || !pressed) return;

      const at = instantAtPx(shown.get(), width.get(), pressed.x);
      scheduleOnRN(tap, at, pressed.x, pressed.y);
    })
    .onFinalize(() => tappedAt.set(null));

  const pinch = Gesture.Pinch()
    .withRef(state.pinchRef)
    .onTouchesDown((event) => {
      if (event.numberOfTouches > 1) twoFingersDown.set(true);
    })
    // from where both fingers are down. Before that the focal point is the first finger, or none.
    .onStart((event) => {
      // the first finger of a pinch neither seeks nor selects
      tappedAt.set(null);
      zooming.set(true);
      pinchStart.set({ window: shown.get(), focalX: event.focalX, left: 0, width: width.get() });
      scheduleOnRN(measureLeft);
    })
    .onUpdate((event) => {
      const start = pinchStart.get();
      const bounds = limits.get();

      if (!start || !bounds) return;

      const insetPx = inset.get();

      // the pinch works on the part right of the inset, as if it were the whole track
      const next = moveClear(start.window, start.width, insetPx, (from) =>
        pinchWindow(
          { ...start, window: from, left: trackLeft.get() + insetPx, width: start.width - insetPx },
          event.scale,
          event.focalX,
          bounds,
        ),
      );

      shown.set(next);
    })
    .onFinalize(() => {
      twoFingersDown.set(false);

      if (!pinchStart.get()) return;

      pinchStart.set(null);
      zooming.set(false);
      scheduleOnRN(settled, shown.get());
    });

  const wheel = { shown, width, inset, zooming, limits };
  useWheel(root, handlers.onCommit !== undefined, wheel, settled);

  return {
    gesture: Gesture.Simultaneous(scrub, pinch, press),
    onKeyDown,
    onArrowKey,
    onAccessibilityAction,
  };
}

/**
 * Web only. Touch screens drag and pinch. A horizontal scroll pans the window and leaves the line
 * where it is. A trackpad pinch arrives as a scroll with ctrl held and zooms around the pointer.
 */
function useWheel(
  root: RefObject<View | null>,
  enabled: boolean,
  state: Pick<InputState, "shown" | "width" | "inset" | "zooming" | "limits">,
  settled: (next: TimeWindow) => void,
) {
  const { shown, width, inset, zooming, limits } = state;
  const latestSettled = useRef(settled);

  useEffect(() => {
    latestSettled.current = settled;
  });

  useEffect(() => {
    const el = root.current;

    if (!enabled || !IS_WEB || !(el instanceof HTMLElement)) return;

    let pending = 0;
    let zoom = 1;
    let zoomPx = 0;
    let frame = 0;
    let settle: ReturnType<typeof setTimeout> | undefined;

    const settleZoom = () => {
      settle = undefined;
      zooming.set(false);
      latestSettled.current(shown.get());
    };

    const apply = () => {
      frame = 0;
      const dx = pending;
      const factor = zoom;
      const trackWidth = width.get();
      pending = 0;
      zoom = 1;

      const bounds = limits.get();

      if (!(trackWidth > 0) || !bounds) return;

      const show = (next: TimeWindow) => {
        zooming.set(true);
        shown.set(next);
        clearTimeout(settle);
        settle = setTimeout(settleZoom, WHEEL_SETTLE_MS);
      };

      const insetPx = inset.get();

      if (factor !== 1) {
        const from = shown.get();
        const at = instantAtPx(from, trackWidth, zoomPx - el.getBoundingClientRect().left);
        show(moveClear(from, trackWidth, insetPx, (w) => zoomWindow(w, at, factor, bounds)));
      }

      if (dx !== 0) {
        const from = shown.get();
        const deltaMs = dx * msPerPx(from, trackWidth);
        show(moveClear(from, trackWidth, insetPx, (w) => panWindow(w, deltaMs, bounds.bounds)));
      }
    };

    const onWheel = (e: WheelEvent) => {
      if (e.ctrlKey) {
        e.preventDefault();
        zoom *= wheelZoomFactor(e.deltaY, e.deltaMode);
        zoomPx = e.clientX;
      } else {
        // vertical scrolls stay the page's
        if (Math.abs(e.deltaX) <= Math.abs(e.deltaY)) return;

        // and a horizontal one is not the browser's back/forward swipe
        e.preventDefault();
        pending += wheelDeltaPx(e.deltaX, e.deltaMode);
      }

      if (!frame) frame = requestAnimationFrame(apply);
    };

    el.addEventListener("wheel", onWheel, { passive: false });

    return () => {
      el.removeEventListener("wheel", onWheel);
      cancelAnimationFrame(frame);
      clearTimeout(settle);
    };
  }, [root, enabled, shown, width, inset, zooming, limits]);
}
