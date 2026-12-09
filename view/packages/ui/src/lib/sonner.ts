import { colorScheme } from "nativewind";
import { toast as sonnerToast } from "sonner-native";

import { themeColorsFor } from "./theme";
import { toastTones, type TonedToast } from "./toast-tones";

type Options = Parameters<typeof sonnerToast.success>[1];

// sonner-native takes text colour per toast, not per type, so each toned toast carries its own
function withTone(type: TonedToast, options: Options = {}): Options {
  const scheme = colorScheme.get() === "light" ? "light" : "dark";
  const { text } = toastTones(themeColorsFor(scheme), scheme)[type];

  return {
    ...options,
    styles: {
      ...options.styles,
      title: { color: text, ...options.styles?.title },
      description: { color: text, ...options.styles?.description },
    },
  };
}

export const toast: typeof sonnerToast = Object.assign(
  (...args: Parameters<typeof sonnerToast>) => sonnerToast(...args),
  sonnerToast,
  {
    success: (message: string, options?: Options) =>
      sonnerToast.success(message, withTone("success", options)),
    error: (message: string, options?: Options) =>
      sonnerToast.error(message, withTone("error", options)),
    warning: (message: string, options?: Options) =>
      sonnerToast.warning(message, withTone("warning", options)),
  },
);
