// Keep the card's promise tied to the node's actual permission keys, including older cards without keys.
import { t } from "../i18n";
import { offersAlways, type AlwaysCard } from "./offers-always";
import { toolDisplayName } from "./turns";

export { offersAlways };

/** The tool every call of which Always allows, by the manager's name for it without what this call does (#4966:
 *  "Report to supervisor", not "· Done"), else in words (an MCP tool never as mcp__…). */
function alwaysToolName(ix: AlwaysCard): string {
  return ix.tool_name_title || ix.tool_title || toolDisplayName(ix.tool_name);
}

export function alwaysScope(ix: AlwaysCard): string {
  if (!offersAlways(ix)) return "";
  if (ix.always_label) return t("chat-interactions.always_scope_named", { scope: ix.always_label });
  const keys = ix.always_keys ?? [];
  if (ix.agent && ix.agent !== "claude" && !keys.length) return "";
  if (keys.length && keys.every((key) => /^tool:(Read|Edit)\(\/\/.*\/\*\*\)$/.test(key))) {
    return t("chat-interactions.always_scope_directory");
  }
  if (!keys.length || keys.every((key) => key === `tool:${ix.tool_name}`)) {
    return ix.tool_name === "Bash"
      ? t("chat-interactions.always_scope_commands")
      : t("chat-interactions.always_scope_tool", { tool: alwaysToolName(ix) });
  }
  return t("chat-interactions.always_scope_saved");
}
