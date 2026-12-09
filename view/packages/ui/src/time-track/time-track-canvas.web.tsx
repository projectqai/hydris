import { useCallback, useEffect, useRef } from "react";
import { useAnimatedReaction } from "react-native-reanimated";
import { scheduleOnRN } from "react-native-worklets";

import { drawnCovers, keptDrawnWindow, type TimeWindow } from "../lib/time-window";
import type { GlyphsCanvasProps, SpansCanvasProps } from "./time-track-canvas";
import {
  type Box,
  contentTransform,
  hatchLines,
  linePoints,
  shownGlyphs,
  spanBox,
  type TimeTrackGlyphFigure,
  type TimeTrackLayer,
  type TimeTrackLine,
  type TimeTrackPaint,
} from "./time-track-paint";

function prepare(canvas: HTMLCanvasElement, width: number, height: number, pixelRatio: number) {
  const pixelWidth = Math.round(width * pixelRatio);
  const pixelHeight = Math.round(height * pixelRatio);

  if (canvas.width !== pixelWidth || canvas.height !== pixelHeight) {
    canvas.width = pixelWidth;
    canvas.height = pixelHeight;
  }

  const ctx = canvas.getContext("2d");

  if (!ctx) return null;

  ctx.setTransform(pixelRatio, 0, 0, pixelRatio, 0, 0);
  ctx.clearRect(0, 0, width, height);

  return ctx;
}

function apply(ctx: CanvasRenderingContext2D, paint: TimeTrackPaint) {
  ctx.globalAlpha = paint.opacity ?? 1;

  if (paint.stroke || paint.hatch) {
    ctx.lineWidth = paint.stroke ?? 1;
    ctx.strokeStyle = paint.color;
    ctx.stroke();
  } else {
    ctx.fillStyle = paint.color;
    ctx.fill();
  }
}

/** An outline is drawn inside its box, so it ends where a fill of the same box would. */
function traceBox(ctx: CanvasRenderingContext2D, box: Box, stroke = 0) {
  const inset = stroke / 2;
  ctx.rect(box.x + inset, box.y + inset, box.width - stroke, box.height - stroke);
}

function paintLayer(ctx: CanvasRenderingContext2D, layer: TimeTrackLayer, boxes: readonly Box[]) {
  const { hatch, stroke = 0 } = layer.paint;
  ctx.beginPath();

  if (!hatch) {
    for (const box of boxes) traceBox(ctx, box, stroke);

    apply(ctx, layer.paint);

    return;
  }

  ctx.save();

  for (const box of boxes) ctx.rect(box.x, box.y, box.width, box.height);

  ctx.clip();
  ctx.beginPath();

  for (const box of boxes) {
    for (const { x1, y1, x2, y2 } of hatchLines(box, hatch)) {
      ctx.moveTo(x1, y1);
      ctx.lineTo(x2, y2);
    }
  }

  apply(ctx, layer.paint);
  ctx.restore();
}

function paintLine(
  ctx: CanvasRenderingContext2D,
  line: TimeTrackLine,
  window: TimeWindow,
  width: number,
) {
  ctx.beginPath();

  linePoints(line, window, width).forEach(({ x, y }, i) => {
    if (i === 0) ctx.moveTo(x, y);
    else ctx.lineTo(x, y);
  });

  ctx.lineJoin = "round";
  apply(ctx, line.paint);
}

function traceGlyph(ctx: CanvasRenderingContext2D, figure: TimeTrackGlyphFigure, box: Box) {
  const { x, y, width, height } = box;

  switch (figure) {
    case "square":
      ctx.rect(x, y, width, height);
      break;
    case "triangle":
      ctx.moveTo(x, y + height);
      ctx.lineTo(x + width / 2, y);
      ctx.lineTo(x + width, y + height);
      ctx.closePath();
      break;
    case "diamond":
      ctx.moveTo(x + width / 2, y);
      ctx.lineTo(x + width, y + height / 2);
      ctx.lineTo(x + width / 2, y + height);
      ctx.lineTo(x, y + height / 2);
      ctx.closePath();
      break;
    case "circle":
      ctx.moveTo(x + width, y + height / 2);
      ctx.arc(x + width / 2, y + height / 2, width / 2, 0, 2 * Math.PI);
      break;
  }
}

export function SpansCanvas({
  layers,
  rows,
  lines,
  window,
  shown,
  width,
  height,
  pixelRatio,
  trackWidth,
  scrollY,
}: SpansCanvasProps) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const painted = useRef<TimeWindow | null>(null);
  const request = useRef(0);
  const latestPaint = useRef(() => {});

  const place = (to: TimeWindow) => {
    const el = canvas.current;

    if (!el || !painted.current) return;

    if (!drawnCovers(painted.current, to)) {
      repaint();

      return;
    }

    const { scale, translate } = contentTransform(painted.current, to, trackWidth, width);
    el.style.transform = `translateX(${translate}px) scaleX(${scale})`;
  };

  // paints only the boxes in view, for spans `offset` px below the list's top
  const paintSpans = (
    ctx: CanvasRenderingContext2D,
    at: TimeWindow,
    spanLayers: readonly TimeTrackLayer[],
    offset: number,
    top: number,
  ) => {
    for (const layer of spanLayers) {
      const boxes = layer.spans.flatMap((span) => {
        const box = spanBox(span, layer, at, width, pixelRatio);
        const inView = box && box.y + offset + box.height >= top && box.y + offset <= top + height;

        return inView ? [box] : [];
      });

      paintLayer(ctx, layer, boxes);
    }
  };

  const paint = () => {
    const el = canvas.current;
    const ctx = el && prepare(el, width, height, pixelRatio);

    if (!ctx) return;

    const to = shown.get();
    const at = keptDrawnWindow(painted.current ?? window, to);
    const top = scrollY?.get() ?? 0;
    ctx.translate(0, -top);
    paintSpans(ctx, at, layers, 0, top);

    for (const row of rows) {
      ctx.translate(0, row.top);
      paintSpans(ctx, at, row.layers, row.top, top);
      ctx.translate(0, -row.top);
    }

    for (const line of lines) paintLine(ctx, line, at, width);

    painted.current = at;
    place(to);
  };

  useEffect(() => {
    latestPaint.current = paint;
  });

  const repaint = useCallback(() => {
    if (request.current) return;

    request.current = requestAnimationFrame(() => {
      request.current = 0;
      latestPaint.current();
    });
  }, []);

  useEffect(() => repaint(), [layers, rows, lines, window, width, height, pixelRatio, repaint]);

  useEffect(
    () => () => {
      cancelAnimationFrame(request.current);
      request.current = 0;
    },
    [],
  );

  useAnimatedReaction(
    () => shown.get(),
    (to, previous) => {
      if (to !== previous) scheduleOnRN(place, to);
    },
  );

  useAnimatedReaction(
    () => scrollY?.get(),
    (top, previous) => {
      if (top !== previous) scheduleOnRN(repaint);
    },
  );

  return (
    <canvas
      ref={canvas}
      style={{ position: "absolute", left: 0, top: 0, width, height, transformOrigin: "0 0" }}
    />
  );
}

// Painted again whenever the shown window moves, so the glyphs keep their size.
export function GlyphsCanvas({ glyphs, shown, width, height, pixelRatio }: GlyphsCanvasProps) {
  const canvas = useRef<HTMLCanvasElement>(null);
  const request = useRef(0);

  const repaint = useCallback(() => {
    if (request.current) return;

    request.current = requestAnimationFrame(() => {
      request.current = 0;
      const el = canvas.current;
      const ctx = el && prepare(el, width, height, pixelRatio);

      if (!ctx) return;

      for (const { glyph, box } of shownGlyphs(glyphs, shown.get(), width, pixelRatio)) {
        for (const paint of glyph.paints) {
          ctx.beginPath();
          traceGlyph(ctx, glyph.figure, box);
          apply(ctx, paint);
        }
      }
    });
  }, [glyphs, shown, width, height, pixelRatio]);

  useEffect(() => {
    repaint();
  }, [glyphs, width, height, pixelRatio, repaint]);

  useEffect(() => () => cancelAnimationFrame(request.current), []);

  useAnimatedReaction(
    () => shown.get(),
    (to, previous) => {
      if (to !== previous) scheduleOnRN(repaint);
    },
  );

  return (
    <canvas
      ref={canvas}
      style={{ position: "absolute", left: 0, top: 0, width, height, pointerEvents: "none" }}
    />
  );
}
