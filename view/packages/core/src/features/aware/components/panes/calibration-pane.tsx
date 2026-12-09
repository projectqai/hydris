import { useThemeColors } from "@hydris/ui/lib/theme";
import { Maximize2, Minus, Plus } from "lucide-react-native";
import { memo, useCallback, useEffect, useRef, useState } from "react";
import { type LayoutChangeEvent, Platform, Pressable, Text, View } from "react-native";
import Svg, { Circle, G, Line, Path, Rect } from "react-native-svg";

import { codeCells } from "./clock-code";

/**
 * Patterns to point a camera at, shown on this screen.
 *
 * - clock: the time in ms (mod 100000), a machine-readable strip of it (codeCells) and a bar
 *   sweeping once a second. A camera filming it, shown next to it, shows its own glass-to-glass
 *   latency: the difference between the two clocks, which a program can read from their strips.
 * - checkerboard: for the camera's intrinsics and lens distortion (OpenCV's
 *   findChessboardCorners); its inner corners are what is found.
 * - star: a Siemens star, for focus: the blurred disc in its middle shrinks as focus improves.
 * - levels: a grey ramp and colour bars, for exposure, clipping and white balance.
 * - grid: lines, circles and a crosshair, for distortion and alignment.
 * - flash: black and white in turn, with a counter: for frame timing and dropped frames.
 */
type Pattern = "clock" | "checkerboard" | "star" | "levels" | "grid" | "flash";

const PATTERNS: { id: Pattern; label: string }[] = [
  { id: "clock", label: "Clock" },
  { id: "checkerboard", label: "Checkerboard" },
  { id: "star", label: "Focus" },
  { id: "levels", label: "Levels" },
  { id: "grid", label: "Grid" },
  { id: "flash", label: "Flash" },
];

const WHITE = "#ffffff";
const BLACK = "#000000";
const MONO = Platform.select({ web: "'DejaVu Sans Mono', Menlo, monospace", default: "monospace" });

// the time now, unix ms, every frame the screen draws, while mounted: the frame's own time (when
// it is drawn), not when the callback happened to run
function useNow(active: boolean) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return;
    let id = 0;
    const tick = (frame: number) => {
      setNow(performance.timeOrigin + frame);
      id = requestAnimationFrame(tick);
    };
    id = requestAnimationFrame(tick);
    return () => cancelAnimationFrame(id);
  }, [active]);
  return now;
}

// of the font's em: the advance of a digit
const DIGIT_ADVANCE = 0.602;

function ClockPattern({ w, h }: { w: number; h: number }) {
  const now = useNow(true);
  const text = String(Math.floor(now) % 100000).padStart(5, "0");
  // five digits of a monospace font are about 3 em wide
  const size = Math.max(12, Math.min(w / 3.2, h / 2.4));
  const barW = w * 0.9;
  const dotW = barW * 0.04;
  const cells = codeCells(now);
  // as wide as the digits' cells: a reader finds where the cells are from the digits it can read
  const stripW = text.length * DIGIT_ADVANCE * size;
  return (
    <View className="flex-1 items-center justify-center" style={{ backgroundColor: WHITE }}>
      <Text
        style={{
          fontFamily: MONO,
          fontWeight: "700",
          fontSize: size,
          lineHeight: size * 1.1,
          color: BLACK,
          fontVariant: ["tabular-nums"],
        }}
      >
        {text}
      </Text>
      <View
        accessibilityLabel="Time code"
        style={{ flexDirection: "row", width: stripW, height: size * 0.3 }}
      >
        {cells.map((black, i) => (
          <View key={i} style={{ flex: 1, backgroundColor: black ? BLACK : WHITE }} />
        ))}
      </View>
      <View
        style={{
          width: barW,
          height: Math.max(8, h * 0.06),
          marginTop: h * 0.03,
          borderWidth: 3,
          borderColor: BLACK,
        }}
      >
        <View
          style={{
            position: "absolute",
            top: 0,
            bottom: 0,
            width: dotW,
            left: ((now % 1000) / 1000) * (barW - dotW - 6),
            backgroundColor: BLACK,
          }}
        />
      </View>
    </View>
  );
}

function Checkerboard({ w, h, cols, rows }: { w: number; h: number; cols: number; rows: number }) {
  // a quiet zone of one square around the board, white
  const sq = Math.floor(Math.min(w / (cols + 2), h / (rows + 2)));
  const bw = sq * cols;
  const bh = sq * rows;
  const squares = [];
  for (let r = 0; r < rows; r++) {
    for (let c = 0; c < cols; c++) {
      if ((r + c) % 2 === 0) {
        squares.push(<Rect key={`${r}-${c}`} x={c * sq} y={r * sq} width={sq} height={sq} />);
      }
    }
  }
  return (
    <View className="flex-1 items-center justify-center" style={{ backgroundColor: WHITE }}>
      <Svg width={bw} height={bh} viewBox={`0 0 ${bw} ${bh}`}>
        <Rect x={0} y={0} width={bw} height={bh} fill={WHITE} />
        <G fill={BLACK}>{squares}</G>
      </Svg>
    </View>
  );
}

function SiemensStar({ w, h }: { w: number; h: number }) {
  const spokes = 36;
  const r = Math.min(w, h) * 0.46;
  const paths = [];
  for (let i = 0; i < spokes; i++) {
    const a0 = (2 * Math.PI * 2 * i) / (2 * spokes);
    const a1 = (2 * Math.PI * (2 * i + 1)) / (2 * spokes);
    const d = `M0 0 L${r * Math.cos(a0)} ${r * Math.sin(a0)} A${r} ${r} 0 0 1 ${r * Math.cos(a1)} ${r * Math.sin(a1)} Z`;
    paths.push(<Path key={i} d={d} />);
  }
  return (
    <View className="flex-1 items-center justify-center" style={{ backgroundColor: WHITE }}>
      <Svg
        width={2 * r + 4}
        height={2 * r + 4}
        viewBox={`${-r - 2} ${-r - 2} ${2 * r + 4} ${2 * r + 4}`}
      >
        <G fill={BLACK}>{paths}</G>
        <Circle r={r} fill="none" stroke={BLACK} strokeWidth={2} />
        <Circle r={r * 0.1} fill="none" stroke="#808080" strokeWidth={1} />
      </Svg>
    </View>
  );
}

const BARS = [
  "#ffffff",
  "#ffff00",
  "#00ffff",
  "#00ff00",
  "#ff00ff",
  "#ff0000",
  "#0000ff",
  "#000000",
];
const STEPS = 16;

function Levels({ w, h }: { w: number; h: number }) {
  const barH = h * 0.55;
  const rampH = h - barH;
  const label = Math.max(9, Math.min(14, w / STEPS / 3));
  return (
    <View className="flex-1" style={{ backgroundColor: BLACK }}>
      <Svg width={w} height={h}>
        {BARS.map((c, i) => (
          <Rect
            key={c}
            x={(i * w) / BARS.length}
            y={0}
            width={w / BARS.length + 1}
            height={barH}
            fill={c}
          />
        ))}
        {Array.from({ length: STEPS }, (_, i) => {
          const v = Math.round((i * 255) / (STEPS - 1));
          const hex = v.toString(16).padStart(2, "0");
          return (
            <Rect
              key={v}
              x={(i * w) / STEPS}
              y={barH}
              width={w / STEPS + 1}
              height={rampH}
              fill={`#${hex}${hex}${hex}`}
            />
          );
        })}
      </Svg>
      <View style={{ position: "absolute", left: 0, right: 0, bottom: 2, flexDirection: "row" }}>
        {Array.from({ length: STEPS }, (_, i) => {
          const v = Math.round((i * 255) / (STEPS - 1));
          return (
            <Text
              key={v}
              style={{
                width: w / STEPS,
                textAlign: "center",
                fontSize: label,
                fontFamily: MONO,
                color: v < 128 ? WHITE : BLACK,
              }}
            >
              {v}
            </Text>
          );
        })}
      </View>
    </View>
  );
}

function Grid({ w, h }: { w: number; h: number }) {
  const step = Math.max(16, Math.min(w, h) / 12);
  const cx = w / 2;
  const cy = h / 2;
  const lines = [];
  for (let x = cx % step; x <= w; x += step)
    lines.push(<Line key={`v${x}`} x1={x} y1={0} x2={x} y2={h} />);
  for (let y = cy % step; y <= h; y += step)
    lines.push(<Line key={`h${y}`} x1={0} y1={y} x2={w} y2={y} />);
  const rMax = Math.hypot(cx, cy);
  const circles = [];
  for (let r = step * 2; r < rMax; r += step * 2)
    circles.push(<Circle key={r} cx={cx} cy={cy} r={r} />);
  return (
    <View className="flex-1" style={{ backgroundColor: WHITE }}>
      <Svg width={w} height={h}>
        <G stroke="#000000" strokeWidth={1}>
          {lines}
        </G>
        <G stroke="#0066ff" strokeWidth={1} fill="none">
          {circles}
        </G>
        <G stroke="#ff0000" strokeWidth={2}>
          <Line x1={cx} y1={0} x2={cx} y2={h} />
          <Line x1={0} y1={cy} x2={w} y2={cy} />
          <Rect x={1} y={1} width={w - 2} height={h - 2} fill="none" />
        </G>
      </Svg>
    </View>
  );
}

function Flash({ w, h }: { w: number; h: number }) {
  const now = useNow(true);
  const n = Math.floor(now / 500);
  const on = n % 2 === 0;
  const size = Math.max(12, Math.min(w / 4, h / 3));
  return (
    <View
      className="flex-1 items-center justify-center"
      style={{ backgroundColor: on ? WHITE : BLACK }}
    >
      <Text
        style={{ fontFamily: MONO, fontWeight: "700", fontSize: size, color: on ? BLACK : WHITE }}
      >
        {String(n % 1000).padStart(3, "0")}
      </Text>
    </View>
  );
}

function Stepper({
  label,
  value,
  onChange,
  min,
  max,
}: {
  label: string;
  value: number;
  onChange: (v: number) => void;
  min: number;
  max: number;
}) {
  const t = useThemeColors();
  return (
    <View className="flex-row items-center gap-1">
      <Text className="text-11 text-on-surface/70 font-sans">{label}</Text>
      <Pressable
        aria-label={`Fewer ${label}`}
        hitSlop={6}
        onPress={() => onChange(Math.max(min, value - 1))}
        className="hover:bg-glass-hover rounded p-0.5"
      >
        <Minus size={12} strokeWidth={2} color={t.iconSubtle} />
      </Pressable>
      <Text className="text-11 text-on-surface font-mono">{value}</Text>
      <Pressable
        aria-label={`More ${label}`}
        hitSlop={6}
        onPress={() => onChange(Math.min(max, value + 1))}
        className="hover:bg-glass-hover rounded p-0.5"
      >
        <Plus size={12} strokeWidth={2} color={t.iconSubtle} />
      </Pressable>
    </View>
  );
}

export const CalibrationPane = memo(function CalibrationPane() {
  const t = useThemeColors();
  const [pattern, setPattern] = useState<Pattern>("clock");
  const [cols, setCols] = useState(10);
  const [rows, setRows] = useState(7);
  const [size, setSize] = useState({ w: 0, h: 0 });
  const stage = useRef<View>(null);

  const onLayout = useCallback((e: LayoutChangeEvent) => {
    const { width, height } = e.nativeEvent.layout;
    setSize({ w: Math.floor(width), h: Math.floor(height) });
  }, []);

  const fullscreen = useCallback(() => {
    const el = stage.current as unknown as HTMLElement | null;
    el?.requestFullscreen?.().catch(() => {});
  }, []);

  const { w, h } = size;
  return (
    <View className="flex-1" style={{ backgroundColor: t.background }}>
      <View className="border-surface-overlay/10 flex-row flex-wrap items-center gap-1 border-b px-2 py-1">
        {PATTERNS.map((p) => (
          <Pressable
            key={p.id}
            onPress={() => setPattern(p.id)}
            aria-label={`Show ${p.label}`}
            aria-selected={pattern === p.id}
            className={`rounded px-2 py-0.5 ${pattern === p.id ? "bg-glass-active" : "hover:bg-glass-hover"}`}
          >
            <Text
              className={`text-11 font-sans ${pattern === p.id ? "text-on-surface" : "text-on-surface/60"}`}
            >
              {p.label}
            </Text>
          </Pressable>
        ))}
        <View className="flex-1" />
        {pattern === "checkerboard" && (
          <View className="flex-row items-center gap-3">
            <Stepper label="columns" value={cols} onChange={setCols} min={3} max={30} />
            <Stepper label="rows" value={rows} onChange={setRows} min={3} max={30} />
            <Text className="text-11 text-on-surface/60 font-sans">{`${cols - 1}×${rows - 1} inner corners`}</Text>
          </View>
        )}
        {Platform.OS === "web" && (
          <Pressable
            aria-label="Full screen"
            hitSlop={6}
            onPress={fullscreen}
            className="hover:bg-glass-hover rounded p-1"
          >
            <Maximize2 size={12} strokeWidth={2} color={t.iconSubtle} />
          </Pressable>
        )}
      </View>
      <View ref={stage} className="flex-1" onLayout={onLayout} style={{ backgroundColor: WHITE }}>
        {w > 0 && h > 0 && (
          <>
            {pattern === "clock" && <ClockPattern w={w} h={h} />}
            {pattern === "checkerboard" && <Checkerboard w={w} h={h} cols={cols} rows={rows} />}
            {pattern === "star" && <SiemensStar w={w} h={h} />}
            {pattern === "levels" && <Levels w={w} h={h} />}
            {pattern === "grid" && <Grid w={w} h={h} />}
            {pattern === "flash" && <Flash w={w} h={h} />}
          </>
        )}
      </View>
    </View>
  );
});
