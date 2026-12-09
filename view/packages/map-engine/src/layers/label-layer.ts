import { TextLayer } from "@deck.gl/layers";

import type { BaseLayer, RGBA } from "../types";
import { NO_ROWS } from "./stable-rows";

type LabelText = {
  id: string;
  label: string;
  offsetY: number;
  pixelOffset?: [number, number];
};

type LabelPosition = { id: string; position: [number, number] };

const STYLES: Record<BaseLayer, { text: RGBA; halo: RGBA }> = {
  dark: { text: [255, 255, 255, 255], halo: [0, 0, 0, 255] },
  satellite: { text: [255, 255, 255, 255], halo: [0, 0, 0, 255] },
  street: { text: [20, 20, 20, 255], halo: [255, 255, 255, 255] },
};

const FONT_FAMILY = "Inter, sans-serif";
const FONT_WEIGHT = "500";

export const LABEL_FONT = `${FONT_WEIGHT} 16px ${FONT_FAMILY}`;

// deck.gl SDF mispositions some glyphs, so build the halo manually
const HALO: readonly [number, number][] = [
  [-1, 0],
  [1, 0],
  [0, -1],
  [0, 1],
];

const TEXT: readonly [number, number][] = [[0, 0]];

// the text layer's input as typed arrays, one code point and one position per glyph
export type GlyphData = {
  length: number;
  startIndices: number[];
  attributes: {
    getText: { value: Uint32Array };
    getPosition: { value: Float64Array; size: 2 };
  };
};

// one row per drawn copy of a label
type LabelRow = {
  offsetY: number;
  color: RGBA;
  ox: number;
  oy: number;
};

type LabelStore = {
  copies: readonly [number, number][];
  style: "text" | "halo";
  baseLayer: BaseLayer | null;
  labels: readonly LabelText[] | null;
  rows: LabelRow[];
  data: GlyphData;
  rowsOf: Map<string, number[]>;
  // per row, the position its glyphs were last written at
  writtenAt: Float64Array;
  // moves whenever a build rewrote glyph positions
  version: number;
};

export type LabelGlyphs = { halo: LabelStore; text: LabelStore };

function emptyData(): GlyphData {
  return {
    length: 0,
    startIndices: [0],
    attributes: {
      getText: { value: new Uint32Array(64) },
      getPosition: { value: new Float64Array(128), size: 2 },
    },
  };
}

function createStore(style: LabelStore["style"], copies: LabelStore["copies"]): LabelStore {
  return {
    copies,
    style,
    baseLayer: null,
    labels: null,
    rows: [],
    data: emptyData(),
    rowsOf: new Map(),
    writtenAt: new Float64Array(64),
    version: 0,
  };
}

export function createLabelGlyphs(): LabelGlyphs {
  return { halo: createStore("halo", HALO), text: createStore("text", TEXT) };
}

function codePoints(label: string): number[] {
  return Array.from(label, (character) => character.codePointAt(0)!);
}

function grown<T extends Float64Array | Uint32Array>(array: T, length: number): T {
  if (array.length >= length) return array;

  // SAFETY: the constructor of a typed array builds the same typed array type
  const next = new (array.constructor as new (length: number) => T)(
    Math.max(length, array.length * 2),
  );

  next.set(array);

  return next;
}

function rowOf(store: LabelStore, label: LabelText, copy: number): LabelRow {
  const [dx, dy] = store.copies[copy]!;
  const style = STYLES[store.baseLayer ?? "dark"];

  return {
    offsetY: label.offsetY,
    color: store.style === "halo" ? style.halo : style.text,
    ox: (label.pixelOffset?.[0] ?? 0) + dx,
    oy: (label.pixelOffset?.[1] ?? 0) + dy,
  };
}

function appendRow(store: LabelStore, row: LabelRow, codes: number[]): number {
  const { data } = store;
  const index = data.length;
  const start = data.startIndices[index]!;
  const end = start + codes.length;

  data.attributes.getText.value = grown(data.attributes.getText.value, end);
  data.attributes.getPosition.value = grown(data.attributes.getPosition.value, end * 2);
  data.attributes.getText.value.set(codes, start);
  data.startIndices.push(end);
  data.length++;
  store.rows[index] = row;
  store.writtenAt = grown(store.writtenAt, (index + 1) * 2);
  store.writtenAt[index * 2] = NaN;

  return index;
}

// A label array that is the same object as last time counts as unchanged. Any other array builds every row
// again into a new data object, so deck lays out every row. Deck applies only the latest layers it was given,
// so a diff of one build's changed rows would miss the rows of the builds it skipped.
function update(store: LabelStore, text: readonly LabelText[], baseLayer: BaseLayer) {
  if (store.labels === text && store.baseLayer === baseLayer) return;

  store.baseLayer = baseLayer;
  store.labels = text;
  store.rows = [];
  store.data = emptyData();
  store.rowsOf.clear();

  for (const label of text) {
    const codes = codePoints(label.label);
    const rows = store.copies.map((_, copy) => appendRow(store, rowOf(store, label, copy), codes));

    store.rowsOf.set(label.id, rows);
  }
}

function writePositions(store: LabelStore, positions: readonly LabelPosition[]): boolean {
  const { startIndices } = store.data;
  const glyphPositions = store.data.attributes.getPosition.value;
  const { writtenAt } = store;
  let moved = false;

  for (const { id, position } of positions) {
    const [lng, lat] = position;

    for (const row of store.rowsOf.get(id) ?? []) {
      if (writtenAt[row * 2] === lng && writtenAt[row * 2 + 1] === lat) continue;

      writtenAt[row * 2] = lng;
      writtenAt[row * 2 + 1] = lat;
      moved = true;

      for (let glyph = startIndices[row]!; glyph < startIndices[row + 1]!; glyph++) {
        glyphPositions[glyph * 2] = lng;
        glyphPositions[glyph * 2 + 1] = lat;
      }
    }
  }

  return moved;
}

function buildLayer(
  store: LabelStore,
  id: string,
  show: boolean,
  positions: readonly LabelPosition[],
) {
  // only the position value is replaced, so the text layout stays
  if (show && writePositions(store, positions)) {
    store.version++;
    store.data.attributes = {
      ...store.data.attributes,
      getPosition: { ...store.data.attributes.getPosition },
    };
  }

  const { rows, data } = store;

  return new TextLayer<LabelRow>({
    id,
    data: show ? data : NO_ROWS,
    visible: show,
    updateTriggers: { getPosition: store.version },
    getSize: 12,
    getColor: (_, { index }) => rows[index]!.color,
    getTextAnchor: "middle",
    getAlignmentBaseline: "top",
    getPixelOffset: (_, { index }) => {
      const { ox, oy, offsetY } = rows[index]!;

      return [ox, offsetY / 2 + 4 + oy];
    },
    fontFamily: FONT_FAMILY,
    fontWeight: FONT_WEIGHT,
    fontSettings: { sdf: false, fontSize: 96 },
    characterSet: "auto",
    pickable: false,
  });
}

// the halo layer comes first, so every label's text draws over every halo
export function createLabelLayers(
  glyphs: LabelGlyphs,
  {
    text,
    positions,
    visible,
    baseLayer = "dark",
  }: {
    text: readonly LabelText[];
    positions: readonly LabelPosition[];
    visible: boolean;
    baseLayer?: BaseLayer;
  },
) {
  const show = visible && text.length > 0;

  if (show) {
    update(glyphs.halo, text, baseLayer);
    update(glyphs.text, text, baseLayer);
  }

  return [
    buildLayer(glyphs.halo, "label-halos", show, positions),
    buildLayer(glyphs.text, "labels", show, positions),
  ];
}
