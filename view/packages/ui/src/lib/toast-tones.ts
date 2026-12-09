import type { ColorScheme, ThemeColors } from "./theme";

export type TonedToast = "success" | "error" | "warning";

export type ToastTone = { background: string; border: string; text: string };

function channels(color: string): [number, number, number] {
  const [red = 0, green = 0, blue = 0] = (color.match(/\d+/g) ?? []).map(Number);

  return [red, green, blue];
}

function blendOpaque(color: string, surface: string, amount: number): string {
  const [red, green, blue] = channels(color);
  const [surfaceRed, surfaceGreen, surfaceBlue] = channels(surface);
  const blend = (top: number, bottom: number) => Math.round(top * amount + bottom * (1 - amount));

  return `rgb(${blend(red, surfaceRed)}, ${blend(green, surfaceGreen)}, ${blend(blue, surfaceBlue)})`;
}

function tone(base: string, text: string, surface: string): ToastTone {
  return {
    background: blendOpaque(base, surface, 0.1),
    border: blendOpaque(text, surface, 0.55),
    text,
  };
}

export function toastTones(t: ThemeColors, scheme: ColorScheme): Record<TonedToast, ToastTone> {
  return {
    success: tone(t.green, scheme === "light" ? t.successForeground : t.green, t.card),
    error: tone(t.destructiveRed, t.redForeground, t.card),
    warning: tone(t.pending, t.pendingForeground, t.card),
  };
}
