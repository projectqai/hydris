import { useEffect } from "react";

const openMenuClosers = new Set<() => void>();

export function registerOpenMapMenu(close: () => void): () => void {
  openMenuClosers.add(close);

  return () => {
    openMenuClosers.delete(close);
  };
}

export function useMapMenuEscape(open: boolean, close: () => void) {
  useEffect(() => (open ? registerOpenMapMenu(close) : undefined), [open, close]);
}

export function hasOpenMapMenu(): boolean {
  return openMenuClosers.size > 0;
}

export function closeMapMenus() {
  for (const close of [...openMenuClosers]) close();
}
