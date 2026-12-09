import { toast as sonnerToast } from "sonner";

// sonner-native shows a plain toast as info, so web does too and both carry the info icon
export const toast: typeof sonnerToast = Object.assign(
  (...args: Parameters<typeof sonnerToast>) => sonnerToast.info(...args),
  sonnerToast,
);
