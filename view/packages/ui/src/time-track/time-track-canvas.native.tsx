import {
  Canvas,
  ClipOp,
  createPicture,
  Group,
  PaintStyle,
  Picture,
  rect,
  type SkCanvas,
  Skia,
  type SkPicture,
  StrokeJoin,
} from "@shopify/react-native-skia";
import { useEffect, useMemo } from "react";
import { useDerivedValue, useSharedValue } from "react-native-reanimated";

import type { TimeWindow } from "../lib/time-window";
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
  type TimeTrackSpanRow,
} from "./time-track-paint";

function skiaPaint(paint: TimeTrackPaint) {
  "worklet";

  const skia = Skia.Paint();
  skia.setAntiAlias(true);
  skia.setColor(Skia.Color(paint.color));
  skia.setAlphaf(skia.getAlphaf() * (paint.opacity ?? 1));

  if (paint.stroke || paint.hatch) {
    skia.setStyle(PaintStyle.Stroke);
    skia.setStrokeWidth(paint.stroke ?? 1);
  }

  return skia;
}

function drawLayer(canvas: SkCanvas, layer: TimeTrackLayer, boxes: readonly Box[]) {
  "worklet";

  const paint = skiaPaint(layer.paint);
  const { hatch, stroke = 0 } = layer.paint;

  if (!hatch) {
    const inset = stroke / 2;

    for (const box of boxes) {
      canvas.drawRect(
        rect(box.x + inset, box.y + inset, box.width - 2 * inset, box.height - 2 * inset),
        paint,
      );
    }

    return;
  }

  for (const box of boxes) {
    const path = Skia.PathBuilder.Make();

    for (const { x1, y1, x2, y2 } of hatchLines(box, hatch)) {
      path.moveTo(x1, y1);
      path.lineTo(x2, y2);
    }

    canvas.save();
    canvas.clipRect(rect(box.x, box.y, box.width, box.height), ClipOp.Intersect, true);
    canvas.drawPath(path.detach(), paint);
    canvas.restore();
  }
}

function drawLine(canvas: SkCanvas, line: TimeTrackLine, window: TimeWindow, width: number) {
  "worklet";

  const path = Skia.PathBuilder.Make();

  linePoints(line, window, width).forEach(({ x, y }, i) => {
    if (i === 0) path.moveTo(x, y);
    else path.lineTo(x, y);
  });

  const paint = skiaPaint(line.paint);
  paint.setStrokeJoin(StrokeJoin.Round);
  canvas.drawPath(path.detach(), paint);
}

function glyphPath(figure: TimeTrackGlyphFigure, { x, y, width, height }: Box) {
  "worklet";

  const path = Skia.PathBuilder.Make();

  switch (figure) {
    case "square":
      path.addRect(rect(x, y, width, height));
      break;
    case "triangle":
      path.moveTo(x, y + height);
      path.lineTo(x + width / 2, y);
      path.lineTo(x + width, y + height);
      path.close();
      break;
    case "diamond":
      path.moveTo(x + width / 2, y);
      path.lineTo(x + width, y + height / 2);
      path.lineTo(x + width / 2, y + height);
      path.lineTo(x, y + height / 2);
      path.close();
      break;
    case "circle":
      path.addCircle(x + width / 2, y + height / 2, width / 2);
      break;
  }

  return path.detach();
}

type Drawn = { layer: TimeTrackLayer; boxes: Box[] }[];

type RowDrawing = {
  window: TimeWindow;
  width: number;
  pixelRatio: number;
  picture: SkPicture;
  height: number;
};

// what a row drew, kept while its layers are the same array and the drawn window holds
const ROW_DRAWINGS = new WeakMap<readonly TimeTrackLayer[], RowDrawing>();

function drawnLayers(
  layers: readonly TimeTrackLayer[],
  window: TimeWindow,
  width: number,
  pixelRatio: number,
): Drawn {
  return layers.map((layer) => ({
    layer,
    boxes: layer.spans.flatMap((span) => spanBox(span, layer, window, width, pixelRatio) ?? []),
  }));
}

const bottomOf = (drawn: Drawn, from: number) =>
  drawn.reduce(
    (most, { boxes }) => boxes.reduce((low, box) => Math.max(low, box.y + box.height), most),
    from,
  );

function rowDrawing(row: TimeTrackSpanRow, window: TimeWindow, width: number, pixelRatio: number) {
  const held = ROW_DRAWINGS.get(row.layers);

  if (held?.window === window && held.width === width && held.pixelRatio === pixelRatio)
    return held;

  const drawn = drawnLayers(row.layers, window, width, pixelRatio);
  const height = Math.max(1, bottomOf(drawn, 0));

  const picture = createPicture(
    (canvas: SkCanvas) => {
      for (const { layer, boxes } of drawn) drawLayer(canvas, layer, boxes);
    },
    { width, height },
  );

  const drawing = { window, width, pixelRatio, picture, height };
  ROW_DRAWINGS.set(row.layers, drawing);

  return drawing;
}

// Between recordings, a zoom, a pan or the following clock moves and scales the picture on the UI thread.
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
  const painted = useSharedValue(window);

  // Skia draws in 32-bit floats, so the picture is in px of its window, never in epoch milliseconds
  const picture = useMemo(() => {
    const drawn = drawnLayers(layers, window, width, pixelRatio);
    const placed = rows.map((row) => ({ row, ...rowDrawing(row, window, width, pixelRatio) }));

    // spans that scroll may reach below the canvas, and a picture leaves out what is past its bounds
    const bottom = placed.reduce(
      (low, { row, height: rowHeight }) => Math.max(low, row.top + rowHeight),
      bottomOf(drawn, height),
    );

    return createPicture(
      (canvas: SkCanvas) => {
        for (const { layer, boxes } of drawn) drawLayer(canvas, layer, boxes);

        let y = 0;

        for (const { row, picture: drawing } of placed) {
          canvas.translate(0, row.top - y);
          y = row.top;
          canvas.drawPicture(drawing);
        }

        canvas.translate(0, -y);

        for (const line of lines) drawLine(canvas, line, window, width);
      },
      { width, height: bottom },
    );
  }, [layers, rows, lines, window, width, height, pixelRatio]);

  useEffect(() => {
    painted.set(window);
  }, [painted, window]);

  const transform = useDerivedValue(() => {
    const { scale, translate } = contentTransform(painted.get(), shown.get(), trackWidth, width);

    return [{ translateX: translate }, { translateY: -(scrollY?.get() ?? 0) }, { scaleX: scale }];
  });

  return (
    <Canvas style={{ position: "absolute", left: 0, top: 0, width: trackWidth, height }}>
      <Group transform={transform}>
        <Picture picture={picture} />
      </Group>
    </Canvas>
  );
}

// Recorded again on the UI thread whenever the shown window moves, so the glyphs keep their size.
export function GlyphsCanvas({ glyphs, shown, width, height, pixelRatio }: GlyphsCanvasProps) {
  const picture = useDerivedValue(() =>
    createPicture(
      (canvas: SkCanvas) => {
        for (const { glyph, box } of shownGlyphs(glyphs, shown.get(), width, pixelRatio)) {
          const path = glyphPath(glyph.figure, box);

          for (const paint of glyph.paints) canvas.drawPath(path, skiaPaint(paint));
        }
      },
      { width, height },
    ),
  );

  return (
    <Canvas style={{ position: "absolute", left: 0, top: 0, width, height }} pointerEvents="none">
      <Picture picture={picture} />
    </Canvas>
  );
}
