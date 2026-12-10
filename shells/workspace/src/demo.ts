import type { BlockView, Manifest } from "./types";

const B = "/api/v1/cap-workspace/ui";
export const DEMO_MANIFEST: Manifest = {
  version: 1,
  tabs: [
    { id: "home", title: "Home", route: "home", icon: "◉" },
    { id: "tree", title: "Tree", route: "tree", icon: "⌥" },
    { id: "pools", title: "Pools", route: "pools", icon: "▦" },
  ],
  routes: {
    home: { title: "Home", blocks: [
      { id: "summary", title: "Summary", source: `${B}/summary`, topics: ["cap.workspace.changed"] },
      { id: "attention", title: "Needs attention", source: `${B}/attention`, topics: ["cap.workspace.changed"] },
    ] },
    tree: { title: "Session tree", blocks: [{ id: "tree", title: "Tree", source: `${B}/tree`, topics: ["cap.tree.changed"] }] },
    pools: { title: "Pools", blocks: [{ id: "pools", title: "Pools", source: `${B}/pools`, topics: ["cap.pools.changed"] }] },
  },
};

const demo: Record<string, BlockView> = {
  [`${B}/summary`]: { version: 1, title: "Today", subtitle: "Offline preview (workspace service not online)", sections: [
    { key: "s", items: [
      { type: "statGrid", stats: [{ label: "Running", value: "3", tone: "good" }, { label: "Waiting", value: "1", tone: "warn" }, { label: "Failed", value: "0" }] },
      { type: "progress", label: "Weekly budget", value: 62, max: 100, tone: "info" },
      { type: "metric", label: "Tokens today", value: "1.2M", delta: "+8%" },
    ] },
  ] },
  [`${B}/attention`]: { version: 1, title: "Needs attention", sections: [
    { key: "a", items: [
      { type: "filterChips", key: "f", value: "all", options: [{ value: "all", label: "All" }, { value: "approvals", label: "Approvals" }] },
      { type: "row", title: "Approve plan: refactor auth", subtitle: "Claude Code · 2m ago", badge: "Plan", tone: "warn", action: { kind: "open_route", route: "tree/n2" },
        trailing_actions: [{ label: "Approve", tone: "good", action: { kind: "http", url: "/api/v1/cap-workspace/actions/approve", confirm: "Approve this plan?" } }] },
      { type: "markdown", text: "## Tip\nUse **Customize** to reorder blocks.\n- Toggle tabs\n- Hide blocks" },
      { type: "toggle", key: "quiet", label: "Quiet hours", value: false },
      { type: "picker", key: "p", label: "Runtime", value: "claude", options: [{ value: "claude", label: "Claude Code" }, { value: "codex", label: "Codex" }] },
    ] },
  ] },
  [`${B}/tree`]: { version: 1, title: "Sessions", sections: [{ key: "t", items: [
    { type: "disclosureList", nodes: [
      { key: "n1", title: "Release prep", subtitle: "3 agents", status: "running", default_expanded: true },
      { key: "n2", parent_id: "n1", title: "Refactor auth", status: "waiting", badge: "Plan", action: { kind: "open_sheet", source: `${B}/node/n2` } },
      { key: "n3", parent_id: "n1", title: "Write tests", status: "done", action: { kind: "open_sheet", source: `${B}/node/n3` } },
      { key: "n4", title: "Docs sweep", status: "failed", expandable: true, trailing_actions: [{ label: "Retry", action: { kind: "http", url: "/api/v1/cap-workspace/actions/retry/n4" } }] },
    ] },
  ] }] },
  [`${B}/pools`]: { version: 1, title: "Pools", sections: [{ key: "p", items: [
    { type: "row", title: "Mac mini", subtitle: "2 / 4 slots", badge: "online", tone: "good" },
    { type: "row", title: "Linux box", subtitle: "0 / 2 slots", badge: "idle" },
    { type: "empty", title: "No more pools", subtitle: "Add a computer to grow capacity" },
  ] }] },
};
const nodeSheet = (id: string): BlockView => ({ version: 1, title: `Node ${id}`, sections: [{ key: "d", items: [
  { type: "breadcrumb", parts: [{ label: "Release prep", action: { kind: "open_route", route: "tree" } }, { label: id }] },
  { type: "fileTree", nodes: [{ path: "server/auth/login.go", status: "M" }, { path: "server/auth/login_test.go", status: "A" }] },
  { type: "diff", text: "@@ -1,3 +1,4 @@\n func Login() {\n-  old()\n+  next()\n+  more()\n }" },
  { type: "form", title: "Spawn follow-up", fields: [{ key: "prompt", label: "Prompt", placeholder: "What next?" }], submit: { label: "Spawn", action: { kind: "http", url: `/api/v1/cap-workspace/actions/spawn/${id}` } } },
  { type: "button", label: "Resume", action: { kind: "http", url: `/api/v1/cap-workspace/actions/resume/${id}` } },
] }] });

export function demoBlock(src: string): BlockView | undefined {
  if (demo[src]) return demo[src];
  const m = /\/ui\/node\/(.+)$/.exec(src);
  return m ? nodeSheet(m[1]) : undefined;
}
