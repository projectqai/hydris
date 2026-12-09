import { expect, it } from "vitest";

import { createLabelGlyphs, createLabelLayers } from "../layers/label-layer";

it("draws a multiline asset label at its spread offset below the icon", () => {
  const label = {
    id: "moving",
    label: "frame 17\nmoving",
    offsetY: 79,
    pixelOffset: [-31, 17] satisfies [number, number],
  };

  const glyphs = createLabelGlyphs();

  const [, text] = createLabelLayers(glyphs, {
    text: [label],
    positions: [{ id: label.id, position: [10.713, 70.319] }],
    visible: true,
  });

  const { props } = text!;

  expect(props.fontWeight).toBe("500");

  // SAFETY: the label layers pass their pixel offset as a function of the row
  const getPixelOffset = props.getPixelOffset as Exclude<
    typeof props.getPixelOffset,
    readonly number[]
  >;

  const row = glyphs.text.rows[0]!;

  expect(getPixelOffset(row, { index: 0, data: [], target: [] })).toEqual([-31, 60.5]);
});
