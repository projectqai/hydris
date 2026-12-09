export const TIMING_CONFIG = { duration: 220 };
export const DIVIDER_SIZE = 6;
export const COLLAPSED_PX = 22;

// a split ratio past these shows that side as a collapsed strip
export const COLLAPSED_BELOW = 0.12;
export const COLLAPSED_ABOVE = 0.88;
export const SIZE_COLLAPSED = 30;
export const SIZE_COLLAPSE_FADE = 80;
export const MID_SNAP_POINTS = [0.15, 0.18, 0.25, 0.33, 0.4, 0.5, 0.6, 0.67, 0.75, 0.82, 0.85];

export const Z = {
  FLOATING_WINDOW: 60,
  TOPBAR: 50,
  HEADER: 10,
} as const;
