type AssemblyRuleInput = {
  selectedId: string | null;
  clusteringEnabled: boolean;
  openAssemblyId: string | null;
  // the open root is folded into a cluster by the drawn grouping
  openAssemblyClustered: boolean;
  selectedAssemblyId: string | null;
  renderedEntityIds: ReadonlySet<string>;
};

// An assembly opens when a part is selected outside the map, and closes when its root can no longer show.
// Both change what the map shows, so they run after the build that calls for them.
export function createAssemblyRules({
  onCollapse,
  onExpand,
}: {
  onCollapse: (rootId: string) => void;
  onExpand: (rootId: string) => void;
}) {
  let lastHidden: string | null = null;
  // once per selection, so a later collapse by zoom or cluster is not undone
  let openedFor: string | null = null;

  return ({
    selectedId,
    clusteringEnabled,
    openAssemblyId,
    openAssemblyClustered,
    selectedAssemblyId,
    renderedEntityIds,
  }: AssemblyRuleInput) => {
    const hidden =
      openAssemblyId !== null && (!clusteringEnabled || openAssemblyClustered)
        ? openAssemblyId
        : null;

    if (hidden !== lastHidden) {
      lastHidden = hidden;

      if (hidden !== null) onCollapse(hidden);
    }

    if (selectedAssemblyId === null) {
      openedFor = null;

      return;
    }

    if (openedFor === selectedId) return;

    const isOpen = openAssemblyId === selectedAssemblyId;

    if (!isOpen && !renderedEntityIds.has(selectedAssemblyId)) return;

    openedFor = selectedId;

    if (!isOpen) onExpand(selectedAssemblyId);
  };
}
