// Calls `onTick` with the current time now and again at each moment `next` returns, until it returns null.
// Returns the cancel function, for an effect's cleanup.
export function tickAt(
  next: (now: number) => number | null,
  onTick: (now: number) => void,
): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;

  const tick = () => {
    const now = Date.now();

    onTick(now);

    const at = next(now);

    if (at !== null) timer = setTimeout(tick, at - now);
  };

  tick();

  return () => clearTimeout(timer);
}
