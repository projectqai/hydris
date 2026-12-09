import { useState } from "react";

export function useRefusalUntilAvailable<T>(isAvailable: (refused: T) => boolean) {
  const [refused, setRefused] = useState<T>();

  if (refused !== undefined && isAvailable(refused)) setRefused(undefined);

  return [refused, setRefused] as const;
}
