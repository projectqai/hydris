import { useActiveColorScheme, useThemeColors } from "@hydris/ui/lib/theme";
import { type ToastTone, toastTones } from "@hydris/ui/lib/toast-tones";
import type { CSSProperties } from "react";
import { Toaster } from "sonner";

type ToneVariables = CSSProperties & Record<`--${string}`, string>;

function variables(type: string, { background, border, text }: ToastTone): ToneVariables {
  return { [`--${type}-bg`]: background, [`--${type}-border`]: border, [`--${type}-text`]: text };
}

export function AppToaster() {
  const t = useThemeColors();
  const colorScheme = useActiveColorScheme();
  const tones = toastTones(t, colorScheme);
  const neutral = { background: t.card, border: t.border, text: t.foreground };

  // sonner colours each toast type from these variables once richColors is on
  const style: ToneVariables = {
    ...variables("normal", neutral),
    ...variables("info", neutral),
    ...variables("success", tones.success),
    ...variables("error", tones.error),
    ...variables("warning", tones.warning),
  };

  return (
    <Toaster
      position="top-center"
      offset={68}
      theme={colorScheme}
      richColors
      style={style}
      toastOptions={{
        style: {
          borderWidth: 1,
          borderRadius: 4,
          whiteSpace: "pre-line",
        },
        actionButtonStyle: {
          backgroundColor: t.foreground,
          color: t.card,
          borderRadius: 4,
          fontSize: 13,
          fontWeight: 600,
        },
        cancelButtonStyle: {
          backgroundColor: t.foreground,
          color: t.background,
          borderRadius: 4,
          fontSize: 13,
          fontWeight: 600,
        },
      }}
    />
  );
}
