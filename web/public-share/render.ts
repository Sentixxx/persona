// DOM for one shared message. Every value goes in as textContent: no HTML, links, images or attachments are ever made.
import type { PublicMessage } from "../src/sharing/types";
import type { Translator } from "./i18n";
import { formatToolSummary } from "./tool-format";

export function element<K extends keyof HTMLElementTagNameMap>(tag: K, value?: string, className?: string) {
  const el = document.createElement(tag);
  if (value) el.textContent = value;
  if (className) el.className = className;
  return el;
}

function sharedText(text: string) {
  const body = element("div", undefined, "share-text");
  const lines = text.split("\n");
  let start = 0;
  for (let index = 1; index < lines.length; index++) {
    if (!lines[index - 1].includes("|") || !lines[index].includes("|")) continue;
    const columns = lines[index].trim().replace(/^\||\|$/g, "").split("|");
    if (!columns.every((column) => /^:?-+:?$/.test(column.trim()))) continue;
    let end = index + 1;
    while (end < lines.length && lines[end].includes("|")) end++;
    if (start < index - 1) body.append(lines.slice(start, index - 1).join("\n"));
    const table = element("pre", lines.slice(index - 1, end).join("\n"), "share-table");
    table.tabIndex = 0;
    body.append(table);
    start = end;
    index = end;
  }
  if (start < lines.length) body.append(lines.slice(start).join("\n"));
  return body;
}

/** One message; its work details stay collapsed unless the reader had opened them (super rule 2). */
export function messageView(m: PublicMessage, t: Translator, open = false) {
  const article = element("article", undefined, `public-message public-${m.role}`);
  article.dataset.messageId = m.message_id;
  const body = m.role === "user" ? element("div", m.text, "share-text") : sharedText(m.text);
  article.append(element("h2", t(m.role === "user" ? "public-share.user" : "public-share.assistant"), "public-role"), body);
  if (m.execution?.length) {
    const details = element("details", undefined, "share-work");
    details.open = open;
    details.append(element("summary", t("public-share.work")));
    for (const item of m.execution) {
      const block = element("section", undefined, "share-box");
      if (item.kind === "tool") {
        const tool = formatToolSummary(item, t);
        const title = element("h3", [tool.verb, tool.toolLabel].filter(Boolean).join(" "));
        if (tool.target) title.append(" ", element("code", tool.target, "share-tool-target"));
        block.append(title);
        if (tool.note) block.append(element("p", tool.note));
        if (tool.failed) {
          block.append(element("strong", t("public-share.tool_failed"), "share-warning"));
          if (tool.failureSummary) block.append(element("p", tool.failureSummary, "share-warning"));
        }
        if (!item.results?.length) block.append(element("p", t("public-share.tool_unfinished")));
        const args = tool.extraArgs ?? (!tool.target && !tool.note ? item.arguments : "");
        if (args || tool.outputs.length) {
          const output = element("details");
          output.append(element("summary", t(tool.outputs.length ? "public-share.show_output" : "public-share.arguments")));
          if (args) output.append(element("h4", t("public-share.arguments")), element("pre", args));
          if (tool.outputs.length) output.append(element("h4", t("public-share.results")));
          for (const result of tool.outputs) output.append(element("pre", result));
          block.append(output);
        }
      } else {
        if (item.kind === "agent") block.append(element("h3", t("public-share.report")));
        block.append(sharedText(item.text));
      }
      details.append(block);
    }
    article.append(details);
  }
  return article;
}
