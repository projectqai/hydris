export function str(v: unknown): string | undefined {
  return typeof v === "string" ? v : undefined;
}

export function num(v: unknown): number | undefined {
  return typeof v === "number" ? v : undefined;
}

export function bool(v: unknown): boolean | undefined {
  return typeof v === "boolean" ? v : undefined;
}

// fromEntries defines a "__proto__" key as a plain field.
export function recordOf<T>(
  v: unknown,
  read: (entry: unknown) => T | undefined,
): Record<string, T> | undefined {
  if (!v || typeof v !== "object" || Array.isArray(v)) return undefined;

  return Object.fromEntries(
    Object.entries(v).flatMap(([key, entry]) => {
      const value = read(entry);

      return value === undefined ? [] : [[key, value] as const];
    }),
  );
}
