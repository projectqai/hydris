import { toast } from "@hydris/ui/lib/sonner";
import { useIsScreenLocked } from "@hydris/ui/screen-lock";
import type { Entity } from "@projectqai/proto/world";
import type { LucideIcon } from "lucide-react-native";
import { ChevronLeft, ChevronRight } from "lucide-react-native";
import type { ReactNode } from "react";
import { useMemo, useRef } from "react";
import type { LayoutChangeEvent } from "react-native";
import { Platform, View } from "react-native";
import { Gesture, GestureDetector } from "react-native-gesture-handler";
import { runOnJS } from "react-native-reanimated";

import { useCameraPan } from "../../../../lib/api/use-camera-pan";
import { NotShowingLiveError } from "../../store/entity-store";
import { ManualControlOverlay } from "./manual-control-overlay";

const CHEVRON_OPACITY = 0.55;
const CHEVRON_SIZE = 20;
const CHEVRON_INSET = 6;
const CHEVRON_HALO_COLOR = "rgba(0,0,0,0.55)";
const STRIP_WIDTH_PCT = 40;
const RIGHT_STRIP_OFFSET = (100 - STRIP_WIDTH_PCT) / 100;

function ChevronHint({ Icon, side }: { Icon: LucideIcon; side: "left" | "right" }) {
  return (
    <View
      pointerEvents="none"
      style={{
        position: "absolute",
        [side]: CHEVRON_INSET,
        top: 0,
        bottom: 0,
        justifyContent: "center",
      }}
    >
      <Icon
        size={CHEVRON_SIZE}
        color={CHEVRON_HALO_COLOR}
        strokeWidth={4}
        style={{ position: "absolute" }}
      />
      <Icon
        size={CHEVRON_SIZE}
        color="white"
        strokeWidth={2}
        style={{ opacity: CHEVRON_OPACITY }}
      />
    </View>
  );
}

// The video's own controls (the synced/live switch) keep the bottom of the picture. The video draws
// them inside itself, so they cannot rise above the strips, which would take their taps.
const CONTROLS_BAND = 44;

const stripStyleBase = {
  position: "absolute" as const,
  top: 0,
  bottom: CONTROLS_BAND,
  width: `${STRIP_WIDTH_PCT}%` as const,
  cursor: (Platform.OS === "web" ? "ew-resize" : undefined) as never,
};

export function CameraPanOverlay({
  camera,
  children,
}: {
  camera: Entity | undefined;
  children: ReactNode;
}) {
  if (camera?.manualControl) {
    return <ManualControlOverlay camera={camera}>{children}</ManualControlOverlay>;
  }
  return <TapPanOverlay camera={camera}>{children}</TapPanOverlay>;
}

function TapPanOverlay({ camera, children }: { camera: Entity | undefined; children: ReactNode }) {
  const { enabled, pan } = useCameraPan(camera);
  const isScreenLocked = useIsScreenLocked();
  const widthRef = useRef(0);

  const handleLayout = (e: LayoutChangeEvent) => {
    widthRef.current = e.nativeEvent.layout.width;
  };

  const leftGesture = useMemo(() => {
    const fire = (x: number) => {
      const w = widthRef.current;
      if (w <= 0) return;
      pan((x - w / 2) / (w / 2)).catch((err) => {
        if (!(err instanceof NotShowingLiveError)) throw err;

        toast.error(err.message);
      });
    };
    return Gesture.Tap()
      .enabled(!isScreenLocked)
      .maxDuration(10_000)
      .maxDistance(10_000)
      .onEnd((e, success) => {
        "worklet";
        if (!success) return;
        runOnJS(fire)(e.x);
      });
  }, [pan, isScreenLocked]);

  const rightGesture = useMemo(() => {
    const fire = (xInStrip: number) => {
      const w = widthRef.current;
      if (w <= 0) return;
      const absX = xInStrip + RIGHT_STRIP_OFFSET * w;
      pan((absX - w / 2) / (w / 2)).catch((err) => {
        if (!(err instanceof NotShowingLiveError)) throw err;

        toast.error(err.message);
      });
    };
    return Gesture.Tap()
      .enabled(!isScreenLocked)
      .maxDuration(10_000)
      .maxDistance(10_000)
      .onEnd((e, success) => {
        "worklet";
        if (!success) return;
        runOnJS(fire)(e.x);
      });
  }, [pan, isScreenLocked]);

  if (!enabled) return <>{children}</>;

  return (
    <View style={{ flex: 1 }} onLayout={handleLayout}>
      {children}
      <GestureDetector gesture={leftGesture}>
        <View
          role="button"
          accessibilityLabel="Tap left to pan camera left"
          style={{ ...stripStyleBase, left: 0 }}
        >
          <ChevronHint Icon={ChevronLeft} side="left" />
        </View>
      </GestureDetector>
      <GestureDetector gesture={rightGesture}>
        <View
          role="button"
          accessibilityLabel="Tap right to pan camera right"
          style={{ ...stripStyleBase, right: 0 }}
        >
          <ChevronHint Icon={ChevronRight} side="right" />
        </View>
      </GestureDetector>
    </View>
  );
}
