import type { Color } from "@deck.gl/core";
import { describe, expect, it } from "vitest";

import { createLabelGlyphs, createLabelLayers, type GlyphData } from "./label-layer";
import { createRowCache } from "./stable-rows";

type Label = {
  id: string;
  position: [number, number];
  label: string;
  offsetY: number;
  pixelOffset?: [number, number];
};

type Layers = ReturnType<typeof createLabelLayers>;

// one glyph store and one row cache across builds, so each build sees what the one before kept
function createLabels() {
  const keep = createRowCache();
  const glyphs = createLabelGlyphs();

  return (labels: Label[], baseLayer: "dark" | "street" = "dark") => {
    const text = labels.map(({ id, label, offsetY, pixelOffset }) => ({
      id,
      label,
      offsetY,
      pixelOffset,
    }));

    return createLabelLayers(glyphs, {
      text: keep("label-text", text),
      positions: keep("labels", labels),
      visible: true,
      baseLayer,
    });
  };
}

type Layer = Layers[number];

// SAFETY: the label layers are always given glyph data while labels show
const glyphsOf = (layer: Layer) => layer.props.data as GlyphData;

function drawnCopies(layer: Layer) {
  const glyphData = glyphsOf(layer);
  const { length, startIndices, attributes } = glyphData;
  // SAFETY: the label layers pass their colour as a function of the row
  const getColor = layer.props.getColor as Exclude<Layer["props"]["getColor"], Color>;

  const colorOf = (index: number) =>
    // SAFETY: the colour reads the row index alone, never the row object
    getColor(null as never, { index, data: glyphData, target: [] });

  return Array.from({ length }, (_, row) => {
    const glyphs = Array.from(
      { length: startIndices[row + 1]! - startIndices[row]! },
      (_, i) => startIndices[row]! + i,
    );

    return {
      row,
      label: String.fromCodePoint(...glyphs.map((glyph) => attributes.getText.value[glyph]!)),
      color: [...colorOf(row)],
      positions: glyphs.map((glyph) => [
        attributes.getPosition.value[glyph * 2],
        attributes.getPosition.value[glyph * 2 + 1],
      ]),
    };
  }).filter(({ color }) => (color[3] ?? 255) > 0);
}

// deck lays out every row again for a new data object, unless a data diff narrows it
function laidOutAgain(before: Layer, after: Layer) {
  return after.props.data !== before.props.data && !Object.hasOwn(after.props, "_dataDiff");
}

const tanker: Label = { id: "trk-7", position: [4.112, 51.963], label: "Tanker", offsetY: 22 };
const ferry: Label = { id: "trk-2", position: [4.287, 51.918], label: "Ferry", offsetY: 18 };
const barge: Label = { id: "trk-9", position: [4.203, 51.902], label: "Barge 41", offsetY: 18 };

describe("createLabelLayers", () => {
  it("draws four halo copies under one text copy of each label", () => {
    const render = createLabels();
    const [halos, text] = render([tanker, ferry]);

    expect(halos!.id).toBe("label-halos");
    expect(text!.id).toBe("labels");
    expect(
      drawnCopies(halos!)
        .map(({ label }) => label)
        .sort(),
    ).toEqual([...Array(4).fill("Ferry"), ...Array(4).fill("Tanker")]);
    expect(
      drawnCopies(text!)
        .map(({ label }) => label)
        .sort(),
    ).toEqual(["Ferry", "Tanker"]);
  });

  it("keeps the text layout when labels only move, and draws every glyph at the new positions", () => {
    const render = createLabels();
    const before = render([tanker, ferry]);
    // only the ferry moves, and only in longitude, so a glyph left at its old place shows
    const after = render([tanker, { ...ferry, position: [4.281, 51.918] }]);

    for (const [i, layer] of after.entries()) {
      expect(layer.props.data).toBe(before[i]!.props.data);
      expect(layer.props.updateTriggers.getPosition).not.toBe(
        before[i]!.props.updateTriggers.getPosition,
      );

      for (const { label, positions } of drawnCopies(layer)) {
        for (const position of positions) {
          expect(position).toEqual(label === "Tanker" ? [4.112, 51.963] : [4.281, 51.918]);
        }
      }
    }
  });

  it("lays the labels out again when one leaves, and draws only the others", () => {
    const render = createLabels();
    const [, before] = render([tanker, ferry, barge]);
    const [, after] = render([tanker, barge]);

    expect(laidOutAgain(before!, after!)).toBe(true);
    expect(
      drawnCopies(after!)
        .map(({ label }) => label)
        .sort(),
    ).toEqual(["Barge 41", "Tanker"]);
  });

  it("lays the labels out again when one appears", () => {
    const render = createLabels();
    const [, before] = render([tanker, barge]);
    const [, after] = render([tanker, barge, ferry]);

    expect(laidOutAgain(before!, after!)).toBe(true);
    expect(
      drawnCopies(after!)
        .map(({ label }) => label)
        .sort(),
    ).toEqual(["Barge 41", "Ferry", "Tanker"]);
  });

  // deck applied the first build, skipped the second and got the third, where labels only move
  it("lays out the labels a skipped build changed", () => {
    const render = createLabels();
    const [, applied] = render([tanker, ferry, barge]);
    render([tanker, barge]);
    const [, after] = render([{ ...tanker, position: [4.118, 51.967] }, barge]);

    expect(laidOutAgain(applied!, after!)).toBe(true);
    expect(
      drawnCopies(after!)
        .map(({ label }) => label)
        .sort(),
    ).toEqual(["Barge 41", "Tanker"]);
  });

  it("lays the labels out again when one's text changes", () => {
    const render = createLabels();
    const [, before] = render([tanker, ferry]);
    const [, after] = render([tanker, { ...ferry, label: "Ferry 2" }]);

    expect(laidOutAgain(before!, after!)).toBe(true);
    expect(
      drawnCopies(after!)
        .map(({ label }) => label)
        .sort(),
    ).toEqual(["Ferry 2", "Tanker"]);
  });

  it("lays the labels out again when one gets its spread offset", () => {
    const render = createLabels();
    const [, before] = render([tanker, ferry]);
    const [, after] = render([{ ...tanker, pixelOffset: [14, -6] }, ferry]);

    expect(laidOutAgain(before!, after!)).toBe(true);
  });

  it("lays every row out again in the new colours when the base layer changes", () => {
    const render = createLabels();
    const [, before] = render([tanker]);
    const [halos, text] = render([tanker], "street");

    expect(laidOutAgain(before!, text!)).toBe(true);
    expect(drawnCopies(text!).map(({ color }) => color)).toEqual([[20, 20, 20, 255]]);
    expect(drawnCopies(halos!).map(({ color }) => color)).toEqual(
      Array(4).fill([255, 255, 255, 255]),
    );
  });

  it("draws text from any script, one glyph per code point", () => {
    const render = createLabels();
    const [halos, text] = render([{ ...tanker, label: "Łódź 東京 🚢" }]);
    const copies = [...drawnCopies(halos!), ...drawnCopies(text!)];

    expect(copies.map(({ label }) => label)).toEqual(Array(5).fill("Łódź 東京 🚢"));
    // nine code points, so the ship is one glyph and not two halves
    expect(copies.map(({ positions }) => positions.length)).toEqual(Array(5).fill(9));
  });
});
