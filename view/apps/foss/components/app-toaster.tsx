import { useActiveColorScheme, useThemeColors } from "@hydris/ui/lib/theme";
import { type ToastTone, toastTones } from "@hydris/ui/lib/toast-tones";
import { useWindowDimensions } from "react-native";
import Svg, { Path } from "react-native-svg";
import { Toaster } from "sonner-native";

const TITLE_LINE_HEIGHT = 20;

const ICON_GAP = 16;

const TOAST_GLYPHS = {
  success: {
    viewBox: "0 0 20 20",
    d: "M10 18a8 8 0 100-16 8 8 0 000 16zm3.857-9.809a.75.75 0 00-1.214-.882l-3.483 4.79-1.88-1.88a.75.75 0 10-1.06 1.061l2.5 2.5a.75.75 0 001.137-.089l4-5.5z",
  },
  error: {
    viewBox: "0 0 20 20",
    d: "M18 10a8 8 0 11-16 0 8 8 0 0116 0zm-8-5a.75.75 0 01.75.75v4.5a.75.75 0 01-1.5 0v-4.5A.75.75 0 0110 5zm0 10a1 1 0 100-2 1 1 0 000 2z",
  },
  warning: {
    viewBox: "0 0 24 24",
    d: "M9.401 3.003c1.155-2 4.043-2 5.197 0l7.355 12.748c1.154 2-.29 4.5-2.599 4.5H4.645c-2.309 0-3.752-2.5-2.598-4.5L9.4 3.003zM12 8.25a.75.75 0 01.75.75v3.75a.75.75 0 01-1.5 0V9a.75.75 0 01.75-.75zm0 8.25a.75.75 0 100-1.5.75.75 0 000 1.5z",
  },
  info: {
    viewBox: "0 0 20 20",
    d: "M18 10a8 8 0 11-16 0 8 8 0 0116 0zm-7-4a1 1 0 11-2 0 1 1 0 012 0zM9 9a.75.75 0 000 1.5h.253a.25.25 0 01.244.304l-.459 2.066A1.75 1.75 0 0010.747 15H11a.75.75 0 000-1.5h-.253a.25.25 0 01-.244-.304l.459-2.066A1.75 1.75 0 009.253 9H9z",
  },
};

function ToastIcon({ glyph, color }: { glyph: keyof typeof TOAST_GLYPHS; color: string }) {
  const { viewBox, d } = TOAST_GLYPHS[glyph];

  return (
    <Svg width={TITLE_LINE_HEIGHT} height={TITLE_LINE_HEIGHT} viewBox={viewBox}>
      <Path fill={color} fillRule="evenodd" d={d} />
    </Svg>
  );
}

function surface({ background, border }: ToastTone) {
  return { backgroundColor: background, borderColor: border };
}

const TOAST_WIDTH = 356;
const SCREEN_MARGIN = 16;

export function AppToaster() {
  const t = useThemeColors();
  const colorScheme = useActiveColorScheme();
  const tones = toastTones(t, colorScheme);
  const { width: screenWidth } = useWindowDimensions();
  const toastWidth = Math.min(screenWidth - SCREEN_MARGIN * 2, TOAST_WIDTH);

  return (
    <Toaster
      position="top-center"
      offset={68}
      theme={colorScheme}
      enableStacking
      // sonner-native deletes the oldest toast past this count, which could drop an upload's progress
      visibleToasts={5}
      // with the default zero-height layer, Android gives a swipe on a toast to the map underneath and
      // hides the toast from screen readers
      positionerStyle={{ bottom: 0, width: toastWidth, left: (screenWidth - toastWidth) / 2 }}
      icons={{
        success: <ToastIcon glyph="success" color={tones.success.text} />,
        error: <ToastIcon glyph="error" color={tones.error.text} />,
        warning: <ToastIcon glyph="warning" color={tones.warning.text} />,
        info: <ToastIcon glyph="info" color={t.foreground} />,
      }}
      toastOptions={{
        style: {
          backgroundColor: t.card,
          borderColor: t.border,
          borderWidth: 1,
          borderRadius: 4,
          paddingHorizontal: 16,
          paddingVertical: 10,
          marginHorizontal: 0,
          width: "100%",
        },
        toastContentStyle: { alignItems: "flex-start" as const, gap: ICON_GAP },
        success: surface(tones.success),
        error: surface(tones.error),
        warning: surface(tones.warning),
        titleStyle: {
          color: t.foreground,
          lineHeight: TITLE_LINE_HEIGHT,
        },
        descriptionStyle: {
          color: t.foreground,
        },
        // a top margin here would also pad toasts without buttons, so the buttons' -8px trims
        // the 16px sonner-native adds above them instead
        buttonsStyle: {
          marginLeft: -(TITLE_LINE_HEIGHT + ICON_GAP),
          flexDirection: "column" as const,
          alignItems: "stretch" as const,
          gap: 14,
        },
        actionButtonStyle: {
          backgroundColor: t.foreground,
          borderRadius: 4,
          paddingVertical: 8,
          marginTop: -8,
          justifyContent: "center" as const,
          alignItems: "center" as const,
          alignSelf: "stretch" as const,
        },
        actionButtonTextStyle: {
          color: t.card,
          fontSize: 13,
          fontWeight: "600" as const,
          alignSelf: "center" as const,
        },
        cancelButtonStyle: {
          backgroundColor: t.foreground,
          borderRadius: 4,
          paddingVertical: 8,
          marginTop: -8,
          justifyContent: "center" as const,
          alignItems: "center" as const,
          alignSelf: "stretch" as const,
        },
        cancelButtonTextStyle: {
          color: t.background,
          fontSize: 13,
          fontWeight: "600" as const,
          alignSelf: "center" as const,
        },
      }}
    />
  );
}
