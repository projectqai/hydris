import { DeviceState } from "@projectqai/proto/world";
import { describe, expect, it } from "vitest";

import type { EntityInit } from "../../storybook/entities";
import { entity as entityMessage } from "../../storybook/entities";
import {
  formatTaxonomyKey,
  getAssetCategory,
  getBattleDimension,
  getBattleDimensionRank,
  getDetectionLabel,
  isAsset,
  isRepositionable,
  isTrack,
} from "./use-track-utils";

const SYMBOL = { milStd2525C: "SFGPU-----" };
const GEO = { latitude: 1, longitude: 2 };

const entity = (init: EntityInit = {}) => entityMessage("e", init);

describe("isAsset", () => {
  it("is true with a device state and a symbol, even when pending (zero)", () => {
    const withState = (state: DeviceState) =>
      isAsset(entity({ symbol: SYMBOL, device: { state } }));
    expect(withState(DeviceState.DeviceStateActive)).toBe(true);
    expect(withState(DeviceState.DeviceStatePending)).toBe(true);
  });

  it("is false without a device state, or without a symbol", () => {
    expect(isAsset(entity({ symbol: SYMBOL }))).toBe(false);
    expect(isAsset(entity({ device: { state: DeviceState.DeviceStateActive } }))).toBe(false);
    expect(isAsset(entity({ symbol: SYMBOL, geo: GEO }))).toBe(false);
  });
});

describe("isTrack", () => {
  it("is true only with geo, symbol, and a track component", () => {
    expect(isTrack(entity({ symbol: SYMBOL, geo: GEO, track: {} }))).toBe(true);
  });

  it("is true for a track seen in a camera's image, which has no geo", () => {
    expect(isTrack(entity({ symbol: SYMBOL, track: {}, detection: {} }))).toBe(true);
  });

  it("is false when geo (or a detection), symbol, or track is missing", () => {
    expect(isTrack(entity({ symbol: SYMBOL, geo: GEO }))).toBe(false);
    expect(isTrack(entity({ symbol: SYMBOL, track: {} }))).toBe(false);
    expect(isTrack(entity({ geo: GEO, track: {} }))).toBe(false);
    expect(isTrack(entity({ symbol: SYMBOL, detection: {} }))).toBe(false);
  });
});

describe("isRepositionable", () => {
  it("is true with a symbol and no pose, even when track-owned without geo", () => {
    expect(isRepositionable(entity({ symbol: SYMBOL }))).toBe(true);
    expect(isRepositionable(entity({ symbol: SYMBOL, track: {} }))).toBe(true);
  });

  it("is false without a symbol, or when pose-attached", () => {
    expect(isRepositionable(entity())).toBe(false);
    expect(isRepositionable(entity({ symbol: SYMBOL, pose: {} }))).toBe(false);
  });
});

const symbol = (milStd2525C: string): EntityInit => ({ symbol: { milStd2525C } });

describe("getAssetCategory", () => {
  it("splits a camelCase oneof case, so a new proto kind needs no client change", () => {
    const newerKind = entity({
      classification: { taxonomy: [{ kind: { case: "other", value: {} } }] },
    });
    const kind: { case?: string } = newerKind.classification!.taxonomy[0]!.kind;
    kind.case = "electroOptical";

    expect(getAssetCategory(newerKind)).toBe("Electro Optical");
  });

  it("is Unclassified when the engine sets no taxonomy", () => {
    expect(getAssetCategory(entity(symbol("SFGP------")))).toBe("Unclassified");
    expect(getAssetCategory(entity())).toBe("Unclassified");
  });
});

type Taxonomy = NonNullable<NonNullable<EntityInit["classification"]>["taxonomy"]>;

// the label walks the message with proto reflection, so the fixture must be a real message
const detected = (...taxonomy: Taxonomy) => entityMessage("e", { classification: { taxonomy } });

describe("getDetectionLabel", () => {
  it("names every field the vehicle taxonomy sets, in proto order", () => {
    const land = detected({
      kind: { case: "vehicle", value: { domain: { case: "land", value: {} } } },
    });
    const tracked = detected({
      kind: {
        case: "vehicle",
        value: { domain: { case: "land", value: { kind: { case: "tracked", value: {} } } } },
      },
    });

    expect(getDetectionLabel(land)?.text).toBe("Vehicle · Land");
    expect(getDetectionLabel(tracked)?.text).toBe("Vehicle · Land · Tracked");
  });

  it("keeps the last name and its separator for a middle cut", () => {
    const fixedWing = detected({
      kind: {
        case: "vehicle",
        value: {
          unmanned: {},
          domain: { case: "air", value: { kind: { case: "fixedWing", value: {} } } },
        },
      },
    });

    expect(getDetectionLabel(fixedWing)).toEqual({
      text: "Vehicle · Unmanned · Air · Fixed Wing",
      tailLength: "· Fixed Wing".length,
    });
  });

  it("descends below the top kind for non-vehicle taxonomy too", () => {
    const radar = detected({
      kind: {
        case: "equipment",
        value: { sensor: { emplaced: {}, kind: { case: "radar", value: {} } } },
      },
    });

    expect(getDetectionLabel(radar)?.text).toBe("Equipment · Sensor · Emplaced · Radar");
    expect(getDetectionLabel(detected({ kind: { case: "person", value: {} } }))?.text).toBe(
      "Person",
    );
  });

  it("names the first taxonomy entry when there are several", () => {
    const uncertain = detected(
      { kind: { case: "animal", value: { kind: { case: "air", value: { bird: {} } } } } },
      { kind: { case: "person", value: {} } },
    );

    expect(getDetectionLabel(uncertain)?.text).toBe("Animal · Air · Bird");
  });

  it("is null when the engine sets no taxonomy, so callers pick their own fallback", () => {
    expect(getDetectionLabel(detected())).toBeNull();
  });
});

describe("formatTaxonomyKey", () => {
  it("labels the history's taxonomy key as the entity's own taxonomy is labelled", () => {
    const lighterThanAir = detected({
      kind: {
        case: "vehicle",
        value: {
          unmanned: {},
          domain: { case: "air", value: { kind: { case: "lighterThanAir", value: {} } } },
        },
      },
    });

    expect(formatTaxonomyKey("vehicle.unmanned.air.lighter_than_air")).toBe(
      getDetectionLabel(lighterThanAir)?.text,
    );
  });

  it("labels no taxonomy as unclassified", () => {
    expect(formatTaxonomyKey("")).toBe("Unclassified");
  });
});

describe("getBattleDimension", () => {
  it("reads the dimension from SIDC position [2]", () => {
    expect(getBattleDimension(entity(symbol("SFAP------")))).toBe("Air");
    expect(getBattleDimension(entity(symbol("SFGP------")))).toBe("Ground");
    expect(getBattleDimension(entity(symbol("SFSP------")))).toBe("Sea Surface");
    expect(getBattleDimension(entity(symbol("SFUP------")))).toBe("Subsurface");
  });

  it("is Unknown without a symbol", () => {
    expect(getBattleDimension(entity())).toBe("Unknown");
  });
});

describe("getBattleDimensionRank", () => {
  it("orders dimensions air < ground < sea < subsurface", () => {
    const rank = (sidc: string) => getBattleDimensionRank(entity(symbol(sidc)));
    expect(rank("SFAP------")).toBeLessThan(rank("SFGP------"));
    expect(rank("SFGP------")).toBeLessThan(rank("SFSP------"));
    expect(rank("SFSP------")).toBeLessThan(rank("SFUP------"));
  });

  it("is zero without a dimension", () => {
    expect(getBattleDimensionRank(entity())).toBe(0);
  });
});
