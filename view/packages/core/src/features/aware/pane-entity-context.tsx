import type { ReactNode } from "react";
import { createContext, useContext } from "react";

type PaneEntity = {
  entityId?: string;
  onPin?: () => void;
  collapsed?: boolean;
};

const PaneEntityContext = createContext<PaneEntity>({});

export function PaneEntityProvider({
  entityId,
  onPin,
  collapsed,
  children,
}: PaneEntity & { children: ReactNode }) {
  return (
    <PaneEntityContext.Provider value={{ entityId, onPin, collapsed }}>
      {children}
    </PaneEntityContext.Provider>
  );
}

export function usePaneEntity(): PaneEntity {
  return useContext(PaneEntityContext);
}
