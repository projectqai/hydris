import type { Entity } from "@projectqai/proto/world";
import type { ReactNode } from "react";
import { createContext, useContext, useState } from "react";

import { getDeviceName } from "../../lib/api/use-track-utils";
import type { CameraFeed } from "./components/video-stream/camera-feeds";

type PIPWindow = {
  id: string;
  // the camera
  entityId: string;
  entityName: string;
  // the entity carrying the stream (the camera or one of its stream entities), and its component played
  streamEntityId: string;
  component: string;
  cameraLabel: string | null;
};

type PIPState = {
  windows: PIPWindow[];
};

type PIPContextValue = PIPState & {
  openPIP: (entity: Entity, feed: CameraFeed) => void;
  closePIP: (id: string) => void;
  closeAllPIP: () => void;
  isInPIP: (streamEntityId: string, component: string) => boolean;
};

const PIPContext = createContext<PIPContextValue | null>(null);

const CASCADE_OFFSET = 30;
const DEFAULT_WIDTH = 400;
const DEFAULT_HEIGHT = 300;

let windowIdCounter = 0;
let lastWindowPosition: { x: number; y: number } | null = null;

const generateWindowId = () => `pip-${Date.now()}-${windowIdCounter++}`;

export function updateLastWindowPosition(pos: { x: number; y: number }) {
  lastWindowPosition = pos;
}

function resetLastWindowPosition() {
  lastWindowPosition = null;
}

export function getInitialPosition(
  screenWidth: number,
  screenHeight: number,
  minTop: number,
): { x: number; y: number } {
  if (lastWindowPosition) {
    return {
      x: lastWindowPosition.x + CASCADE_OFFSET,
      y: Math.max(lastWindowPosition.y + CASCADE_OFFSET, minTop),
    };
  }
  return {
    x: (screenWidth - DEFAULT_WIDTH) / 2,
    y: Math.max((screenHeight - DEFAULT_HEIGHT) / 2, minTop),
  };
}

const INITIAL_STATE: PIPState = {
  windows: [],
};

export function PIPProvider({ children }: { children: ReactNode }) {
  const [state, setState] = useState<PIPState>(INITIAL_STATE);

  const openPIP = (entity: Entity, feed: CameraFeed) => {
    setState((prev) => {
      const streamEntityId = feed.entityId;

      if (!streamEntityId) return prev;

      const { component } = feed;
      const exists = prev.windows.some(
        (w) => w.streamEntityId === streamEntityId && w.component === component,
      );
      if (exists) return prev;

      const newWindow: PIPWindow = {
        id: generateWindowId(),
        entityId: entity.id,
        entityName: getDeviceName(entity),
        streamEntityId,
        component,
        cameraLabel: feed.stream.label,
      };

      return {
        windows: [...prev.windows, newWindow],
      };
    });
  };

  const closePIP = (id: string) => {
    setState((prev) => {
      const remaining = prev.windows.filter((w) => w.id !== id);
      if (remaining.length === 0) {
        resetLastWindowPosition();
      }
      return { windows: remaining };
    });
  };

  const closeAllPIP = () => {
    resetLastWindowPosition();
    setState({ windows: [] });
  };

  const isInPIP = (streamEntityId: string, component: string) => {
    return state.windows.some(
      (w) => w.streamEntityId === streamEntityId && w.component === component,
    );
  };

  return (
    <PIPContext.Provider
      value={{
        ...state,
        openPIP,
        closePIP,
        closeAllPIP,
        isInPIP,
      }}
    >
      {children}
    </PIPContext.Provider>
  );
}

export function usePIPContext() {
  const context = useContext(PIPContext);
  if (!context) {
    throw new Error("usePIPContext must be used within PIPProvider");
  }
  return context;
}
