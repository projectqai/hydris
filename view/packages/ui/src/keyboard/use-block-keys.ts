import { useEffect } from "react";

import { type KeyBlock, useKeyboardContext } from "./keyboard-context";

export function useBlockKeys(isBlocked: KeyBlock | null) {
  const { block } = useKeyboardContext();

  useEffect(() => {
    if (!isBlocked) return;

    return block(isBlocked);
  }, [isBlocked, block]);
}
