// Real-time primary label for an in-flight turn capsule (loaded lazily off the first screen via TurnStatusCapsuleBody).
import { t } from "../i18n";
import { isChildSessionStep } from "./child-cards";
import { fileName, toolFile } from "./files";
import { isAgentStep, type ToolStep, type WorkGroupNode, type WorkLineStyle, type WorkNode } from "./work-groups";

const READ_ACTION_TOOLS = new Set(["Read", "NotebookRead"]);
const EDIT_ACTION_TOOLS = new Set(["Edit", "Write", "MultiEdit", "NotebookEdit", "apply_patch"]);
const CMD_ACTION_TOOLS = new Set(["Bash", "Shell", "shell", "exec_command", "PowerShell"]);
const SEARCH_ACTION_TOOLS = new Set(["Grep", "Glob", "WebSearch"]);

const trimStr = (v: unknown): string => (typeof v === "string" ? v.trim() : "");

function shortenTarget(raw: string, max: number): string {
  const chars = [...raw.replace(/\s+/g, " ").trim()];
  return chars.length <= max ? chars.join("") : `${chars.slice(0, max - 1).join("").trimEnd()}…`;
}

function lastActiveTool(nodes: readonly WorkNode[]): ToolStep | undefined {
  for (let i = nodes.length - 1; i >= 0; i--) {
    const n = nodes[i]!;
    if (n.kind === "group") {
      if (!n.live) continue;
      const inner = lastActiveTool(n.children);
      if (inner) return inner;
    } else if (n.step.kind === "tool" && !n.step.result && !isChildSessionStep(n.step)) {
      return n.step;
    }
  }
  return undefined;
}

/** Count tool calls inside a work-node subtree without allocating intermediate arrays. */
export function countToolSteps(nodes: readonly WorkNode[]): number {
  let total = 0;
  for (const n of nodes) {
    if (n.kind === "group") total += countToolSteps(n.children);
    else if (n.step.kind === "tool") total++;
  }
  return total;
}

/** Real-time primary label for an in-flight turn capsule (Route 2: concrete active action, zero counters).
 *  Agents mode names the running command/file/search/subagent target; Persona mode surfaces orchestrated Agents and
 *  plain file/search intent while never exposing raw shell commands, patterns, URLs, or internal prompts. */
export function liveActionLabel(g: WorkGroupNode, style: WorkLineStyle, fallback?: string): string {
  const base = fallback || t("lib-work-groups.working");
  if (!g.live) return base;
  const active = lastActiveTool(g.children);
  if (!active) return base;

  const name = active.use.tool_name ?? "";
  const raw = active.use.tool_input;
  const inp = raw && typeof raw === "object" && !Array.isArray(raw) ? (raw as Record<string, unknown>) : {};
  const filePath = toolFile(name, inp)?.path ?? (trimStr(inp.file_path) || trimStr(inp.notebook_path) || trimStr(inp.path));

  if (isAgentStep(active) || name === "Workflow") {
    const desc =
      trimStr(inp.description) ||
      trimStr(inp.title) ||
      trimStr(inp.name) ||
      trimStr(inp.subject) ||
      trimStr(inp.workflow) ||
      (style === "agents" ? trimStr(inp.prompt) : "");
    return desc ? t("lib-work-groups.live_agent", { target: shortenTarget(desc, style === "assistant" ? 28 : 30) }) : base;
  }
  if (READ_ACTION_TOOLS.has(name)) return filePath ? t("lib-work-groups.live_read", { target: shortenTarget(fileName(filePath), 34) }) : base;
  if (EDIT_ACTION_TOOLS.has(name)) return filePath ? t("lib-work-groups.live_edit", { target: shortenTarget(fileName(filePath), 34) }) : base;
  if (name === "WebFetch") {
    if (style === "assistant") return base;
    const rawUrl = trimStr(inp.url);
    if (!rawUrl) return base;
    let host = "";
    try {
      host = new URL(rawUrl).hostname;
    } catch {
      host = rawUrl;
    }
    return host ? t("lib-work-groups.live_read", { target: shortenTarget(host, 34) }) : base;
  }
  if (SEARCH_ACTION_TOOLS.has(name)) {
    const rawPath = trimStr(inp.path);
    const query =
      name === "WebSearch"
        ? trimStr(inp.query)
        : style === "assistant"
          ? rawPath ? fileName(rawPath) : ""
          : trimStr(inp.query) || trimStr(inp.pattern) || (rawPath ? fileName(rawPath) : "");
    return query ? t("lib-work-groups.live_search", { target: shortenTarget(query, 34) }) : base;
  }
  if (CMD_ACTION_TOOLS.has(name)) {
    if (style === "assistant") return base;
    const cmdArr = Array.isArray(inp.command) ? inp.command.filter((x): x is string => typeof x === "string").join(" ").trim() : "";
    const cmd = cmdArr || trimStr(inp.command) || trimStr(inp.cmd) || trimStr(inp.description);
    return cmd ? t("lib-work-groups.live_run", { target: shortenTarget(cmd, 38) }) : base;
  }
  return base;
}
