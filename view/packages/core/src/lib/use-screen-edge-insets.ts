import { useRef, useState } from "react";
import { useWindowDimensions, type View } from "react-native";
import { type EdgeInsets, useSafeAreaInsets } from "react-native-safe-area-context";

type Edges = { top: boolean; right: boolean; bottom: boolean; left: boolean };

const NO_EDGES: Edges = { top: false, right: false, bottom: false, left: false };

/**
 * The safe-area insets on the screen edges the view touches, for the controls placed along them.
 * A view away from an edge gets none there, so its drawing can still reach the screen edge.
 */
export function useScreenEdgeInsets() {
  const ref = useRef<View>(null);
  const safe = useSafeAreaInsets();
  const screen = useWindowDimensions();
  const [edges, setEdges] = useState(NO_EDGES);

  const onLayout = () =>
    ref.current?.measureInWindow((x, y, width, height) =>
      setEdges({
        top: y <= 1,
        right: x + width >= screen.width - 1,
        bottom: y + height >= screen.height - 1,
        left: x <= 1,
      }),
    );

  const insets: EdgeInsets = {
    top: edges.top ? safe.top : 0,
    right: edges.right ? safe.right : 0,
    bottom: edges.bottom ? safe.bottom : 0,
    left: edges.left ? safe.left : 0,
  };

  return { ref, onLayout, insets };
}
