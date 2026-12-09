import { useContext } from "react";

import { AnimatedSplit } from "./animated-split";
import { COLLAPSED_PX } from "./constants";
import { CollapsedSizeContext, LeafRendererContext } from "./contexts";
import type { LayoutNode, NodePath } from "./types";

const EMPTY_PATH: NodePath = [];

export function LayoutRenderer({ node, path = EMPTY_PATH }: { node: LayoutNode; path?: NodePath }) {
  const LeafComponent = useContext(LeafRendererContext);
  const collapsedSize = useContext(CollapsedSizeContext);

  if (node.type === "pane") {
    if (!LeafComponent) return null;
    const key =
      node.content.type === "component" ? node.content.componentId : `${path.join("-")}:${node.id}`;
    return <LeafComponent key={key} id={node.id} path={path} content={node.content} />;
  }

  const collapsedPx = (side: LayoutNode) =>
    (side.type === "pane" && collapsedSize?.(side.content)) || COLLAPSED_PX;

  return (
    <AnimatedSplit
      path={path}
      direction={node.direction}
      targetRatio={node.ratio}
      collapsedPx={{ first: collapsedPx(node.first), second: collapsedPx(node.second) }}
      first={<LayoutRenderer node={node.first} path={[...path, "first"]} />}
      second={<LayoutRenderer node={node.second} path={[...path, "second"]} />}
    />
  );
}
