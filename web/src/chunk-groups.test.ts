import { expect, it } from "vitest";
import { chunkGroups } from "./chunk-groups";

it("groups only deferred Mermaid internals and preserves the standalone dependency tree", () => {
  const mermaid = "/node_modules/mermaid/dist/mermaid.core.mjs";
  const core = "/node_modules/mermaid/dist/chunks/core.mjs";
  const shared = "/node_modules/mermaid/dist/chunks/idle-shared.mjs";
  const flow = "/node_modules/mermaid/dist/chunks/flowDiagram.mjs";
  const edges: Record<string, string[]> = {
    standalone: ["switch"],
    switch: ["flags"],
    flags: [],
    palette: [shared],
    [mermaid]: [core, shared, "vendor"],
    [core]: ["flags"],
    [shared]: [],
    [flow]: [core],
    vendor: [],
  };
  const groups = chunkGroups(new Set(["standalone"]), mermaid, {
    getModuleInfo: (id) => ({
      importedIds: edges[id],
      importers: Object.keys(edges).filter((parent) => edges[parent].includes(id)),
    }),
  });
  expect(groups.get(core)).toBe("mermaid-runtime");
  expect(groups.get("flags")).toBe("modules-standalone");
  for (const id of [mermaid, flow, shared, "vendor"]) expect(groups.has(id)).toBe(false);
});
