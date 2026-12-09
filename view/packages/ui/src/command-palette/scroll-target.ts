export type ScrollTarget = { scrollIntoView: (options: ScrollIntoViewOptions) => void };

// on web a view's ref is its DOM element, which can scroll itself into view; a native view cannot
export function isScrollTarget(node: unknown): node is ScrollTarget {
  return (
    typeof node === "object" &&
    node !== null &&
    "scrollIntoView" in node &&
    typeof node.scrollIntoView === "function"
  );
}
