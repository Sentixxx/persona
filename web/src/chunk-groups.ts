interface ModuleGraph {
  getModuleInfo(id: string): { importedIds: readonly string[]; importers: readonly string[] } | null;
}

export function chunkGroups(standalone: ReadonlySet<string>, mermaid: string, graph: ModuleGraph) {
  const groups = new Map<string, string>();
  const bundled = new Set(standalone);
  for (const id of bundled) {
    groups.set(id, "modules-standalone");
    for (const dependency of graph.getModuleInfo(id)?.importedIds ?? []) bundled.add(dependency);
  }
  const directory = mermaid.slice(0, mermaid.lastIndexOf("/") + 1);
  const pending = new Set(graph.getModuleInfo(mermaid)?.importedIds);
  for (const id of pending) {
    if (id === mermaid || !id.startsWith(directory) || groups.has(id)) continue;
    const info = graph.getModuleInfo(id);
    if (!info || info.importers.some((parent) => !parent.startsWith(directory))) continue;
    groups.set(id, "mermaid-runtime");
    for (const dependency of info.importedIds) pending.add(dependency);
  }
  return groups;
}
