import tailwindConfig from "@hydris/tailwind-config";

/** The colour tokens with one value in both themes. */
export type FixedColorToken =
  | "milsymbol-friend"
  | "milsymbol-hostile"
  | "milsymbol-neutral"
  | "milsymbol-unknown";

/**
 * A fixed colour token as a colour value, for what draws without classes (a canvas). Written with
 * commas, which every colour parser reads.
 */
export function tokenColor(token: FixedColorToken): string {
  const value = String(tailwindConfig.theme.extend.colors[token]);
  const [red, green, blue] = value.match(/\d+/g) ?? [];

  return `rgb(${red}, ${green}, ${blue})`;
}
