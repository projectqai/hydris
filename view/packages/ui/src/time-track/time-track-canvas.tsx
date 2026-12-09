import type { SharedValue } from "react-native-reanimated";

import type { TimeWindow } from "../lib/time-window";
import type {
  TimeTrackGlyph,
  TimeTrackLayer,
  TimeTrackLine,
  TimeTrackSpanRow,
} from "./time-track-paint";

type CanvasSize = { width: number; height: number; pixelRatio: number };

export type SpansCanvasProps = CanvasSize & {
  layers: readonly TimeTrackLayer[];
  /** drawn over the layers */
  rows: readonly TimeTrackSpanRow[];
  /** drawn over the rows */
  lines: readonly TimeTrackLine[];
  /** the spans draw once per change of it, `width` px wide */
  window: TimeWindow;
  /** the drawing moves and scales to it */
  shown: SharedValue<TimeWindow>;
  /** the visible track, narrower than the drawing */
  trackWidth: number;
  /** the scroll offset of a list under the spans, whose tops count from the list's top */
  scrollY?: SharedValue<number>;
};

export type GlyphsCanvasProps = CanvasSize & {
  glyphs: readonly TimeTrackGlyph[];
  shown: SharedValue<TimeWindow>;
};

// eslint-disable-next-line @typescript-eslint/no-unused-vars
export function SpansCanvas(props: SpansCanvasProps): React.ReactNode {
  throw new Error("Platform-specific implementation not loaded");
}

// eslint-disable-next-line @typescript-eslint/no-unused-vars
export function GlyphsCanvas(props: GlyphsCanvasProps): React.ReactNode {
  throw new Error("Platform-specific implementation not loaded");
}
