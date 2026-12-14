#!/usr/bin/env node
// Persona MCP proxy for Antigravity (Agy). It sits between the Agy runtime and `personad mcp`.
//
// Two modes:
//  - Folded upstream (ST2, #23568): the Persona server already advertises the fixed core plus
//    persona_tools_search / persona_tool_call. The proxy passes the tool list and calls through untouched, keeping
//    only the agyInputSchema schema cleaning as defense in depth (Gemini rejects empty enums / broken unions).
//  - Legacy upstream (older manager, tool folding off): the original byte-budget trimming keeps the largest useful
//    tools advertised and routes every other tool through the local `persona_call` dispatcher, which rewrites the
//    call to the original tool name.
//
// Keep this entry self-contained: the shipped runtime may move and its generation be pruned before a later relative
// import loads. Only Node built-ins are imported.
import { spawn } from "node:child_process";
import { constants, writeFileSync } from "node:fs";
import { createInterface } from "node:readline";

// --- Schema cleaning for the Gemini/Agy function-declaration validator (mirrors toolschema.Portable). ---
const SCHEMA_MAPS = ["properties", "patternProperties", "$defs", "definitions", "dependentSchemas", "dependencies"];
const SINGLE_SCHEMAS = ["additionalProperties", "additionalItems", "contains", "propertyNames", "not", "if", "then", "else", "unevaluatedProperties", "unevaluatedItems", "contentSchema"];
const SCHEMA_ARRAYS = ["allOf", "anyOf", "oneOf", "prefixItems", "items"];
const isObject = (v) => v !== null && typeof v === "object" && !Array.isArray(v);

function agyInputSchema(s) {
  if (!isObject(s)) return s;
  const p = { ...s };
  // An enum survives only when it is a non-empty array of non-empty strings (Gemini 400s otherwise).
  if (Object.hasOwn(s, "enum") && !(Array.isArray(s.enum) && s.enum.length > 0 && s.enum.every((v) => typeof v === "string" && v.length > 0))) {
    delete p.enum;
  }
  for (const k of SCHEMA_MAPS) {
    if (isObject(s[k])) p[k] = Object.fromEntries(Object.entries(s[k]).map(([n, c]) => [n, agyInputSchema(c)]));
  }
  for (const k of SINGLE_SCHEMAS) {
    if (Object.hasOwn(s, k)) p[k] = agyInputSchema(s[k]);
  }
  for (const k of SCHEMA_ARRAYS) {
    if (Object.hasOwn(s, k)) p[k] = Array.isArray(s[k]) ? s[k].map(agyInputSchema) : agyInputSchema(s[k]);
  }
  return p;
}

// --- Legacy budget and dispatch. ---
const DISPATCH = "persona_call";
const DISPATCH_TOOL = {
  name: DISPATCH,
  description: "Call a Persona tool by name. Omit name to list tools or use query to look up a deferred tool and its arguments.",
  inputSchema: {
    type: "object",
    properties: {
      name: { type: "string", description: "e.g. todo_create" },
      arguments: { type: "object", description: "That tool's own arguments", additionalProperties: true },
      query: { type: "string" },
    },
  },
};
const size = (tool) => Buffer.byteLength(JSON.stringify({ name: tool.name, description: tool.description, inputSchema: tool.inputSchema }));
const DISPATCH_SIZE = size(DISPATCH_TOOL);
const AGENT_CORE = /^(?:task_|report_to_supervisor$|todo_|dispatch_|resource_|file_transfer$|a2a_)/;
const AGENT_BUDGET = 26e3;
const ASST_GATE = /_api$/;
const ASST_CORE = /^(?:ask_user|notify_user|agents_list)$/;
const ASST_HOT = /^(?:agent_read|todo_list|todo_get|kb_search|kb_get|conversations_list|conversation_read|interaction_answer)$/;
const ASST_HELPER = /^(?:conversation_read|interaction_answer)$/;
const ASST_BUDGET = 16e3;
const LEADER_PRIORITY = ["supervision_finish", "agent_read", "todo_create", "agent_send", "task_plan", "task_review", "leader_progress", "todo_update"];

const receipt = process.argv[2] === "--receipt" ? process.argv[3] : undefined;
const offset = receipt ? 4 : 2;
const AGENT_MODE = process.argv[offset] === "--agent";
const [command, ...args] = process.argv.slice(offset + Number(AGENT_MODE));
const child = spawn(command, args, { stdio: ["pipe", "pipe", "inherit"], windowsHide: true });

let lastStatus;
function reportDiscovery(status) {
  if (!receipt || status === lastStatus) return;
  try {
    writeFileSync(receipt, status + "\n", { flag: constants.O_WRONLY | constants.O_APPEND | constants.O_NOFOLLOW });
    lastStatus = status;
  } catch {}
}
process.on("exit", () => reportDiscovery("proxy_exited"));

let closing = false;
let exitCode = 0;
let killTimer;
function shutdown(signal = "SIGTERM", code = 0) {
  if (closing) return;
  closing = true;
  exitCode = code;
  process.stdin.pause();
  child.stdin.end();
  child.kill(signal);
  killTimer = setTimeout(() => child.kill("SIGKILL"), 3e3);
  killTimer.unref();
}
child.on("error", (err) => {
  process.stderr.write(`persona mcp proxy: ${err.message}\n`);
  if (!child.pid) process.exit(1);
  shutdown("SIGTERM", 1);
});
child.on("exit", (code, signal) => {
  clearTimeout(killTimer);
  process.exit(closing ? exitCode : (code ?? (signal ? 1 : 0)));
});
for (const signal of ["SIGTERM", "SIGINT"]) process.on(signal, () => shutdown(signal));
for (const e of ["end", "close"]) process.stdin.on(e, () => shutdown());
for (const s of [process.stdin, child.stdin, process.stdout]) s.on("error", () => shutdown("SIGTERM", 1));

const send = (msg) => process.stdout.write(JSON.stringify(msg) + "\n");

const CATALOG_MAX_BYTES = 8000;
let names = null;
let hidden = new Map();
const pendingLists = new Set();
const pendingDispatch = new Map();

function parameterHint(schema) {
  const required = Array.isArray(schema?.required) ? schema.required.filter((name) => typeof name === "string") : [];
  const requiredNames = new Set(required);
  const optional = Object.keys(schema?.properties ?? {}).sort().filter((name) => !requiredNames.has(name));
  const params = [...Array.from(requiredNames, (name) => name + "*"), ...optional];
  if (!params.length) return "";
  let hint = "params: ";
  for (const [i, param] of params.entries()) {
    const next = (i ? ", " : "") + param;
    if (Buffer.byteLength(hint + next) > 240) return hint + (i ? ", ..." : "...");
    hint += next;
  }
  return hint;
}

function trimSummary(text, max) {
  const clean = String(text || "").trim().replace(/\s+/g, " ");
  if (Buffer.byteLength(clean) <= max) return clean;
  let head = "";
  for (const char of clean) {
    if (Buffer.byteLength(head + char) > max - 3) break;
    head += char;
  }
  const dot = head.indexOf(". ");
  if (dot >= 40) return head.slice(0, dot + 1);
  const space = head.lastIndexOf(" ");
  return (space >= head.length / 2 ? head.slice(0, space) : head) + "...";
}

function schemaShape(schema) {
  const shape = {};
  if (typeof schema?.type === "string") shape.type = schema.type;
  if (Array.isArray(schema?.required)) shape.required = schema.required;
  return shape;
}

function compactSchema(schema) {
  if (!isObject(schema?.properties)) return schema ?? {};
  const compact = schemaShape(schema);
  if (schema.additionalProperties === false) compact.additionalProperties = false;
  compact.properties = Object.fromEntries(Object.entries(schema.properties).map(([name, prop]) => {
    const shape = schemaShape(prop);
    if (Array.isArray(prop?.enum) && prop.enum.length <= 8 && Buffer.byteLength(JSON.stringify(prop.enum)) <= 120) shape.enum = prop.enum;
    if (isObject(prop?.items)) shape.items = schemaShape(prop.items);
    if (prop?.description) shape.description = trimSummary(prop.description, 80);
    return [name, shape];
  }));
  return Buffer.byteLength(JSON.stringify(compact)) < Buffer.byteLength(JSON.stringify(schema)) ? compact : schema;
}

const catalogFits = (text) => Buffer.byteLength(JSON.stringify(text)) <= CATALOG_MAX_BYTES;
const toolDetail = (tool) => `- ${tool.name}: ${tool.description || ""} Arguments: ${JSON.stringify(tool.inputSchema ?? {})}`;

function searchCatalog(query) {
  const words = query.split(/\s+/);
  const matches = [];
  for (const tool of hidden.values()) {
    const name = tool.name.toLowerCase();
    const description = (tool.description || "").toLowerCase();
    if (name === query) {
      const full = `Matching deferred Persona tools:\n${toolDetail(tool)}`;
      if (catalogFits(full)) return full;
      matches.length = 0;
      matches.push({ tool, rank: 0 });
      break;
    } else if (name.startsWith(query)) matches.push({ tool, rank: 1 });
    else if (words.every((word) => name.includes(word))) matches.push({ tool, rank: 2 });
    else if (words.some((word) => description.includes(word))) matches.push({ tool, rank: 3 });
  }
  if (!matches.length) return "No deferred tools match that query.";
  matches.sort((left, right) => left.rank - right.rank || left.tool.name.localeCompare(right.tool.name));
  const intro = "Matching deferred Persona tools. Use query with an exact name for full arguments:";
  let text = intro;
  const more = "\nMore tools match. Narrow the query to see them.";
  for (const { tool } of matches) {
    let detail = toolDetail({ name: tool.name, description: trimSummary(tool.description, 160), inputSchema: compactSchema(tool.inputSchema) });
    if (!catalogFits(`${intro}\n${detail}${more}`)) {
      detail = `- ${tool.name}: ${parameterHint(tool.inputSchema) || "no named parameters"}`;
    }
    if (!catalogFits(`${text}\n${detail}${more}`)) return text + more;
    text += "\n" + detail;
  }
  return text;
}

function dispatchCatalog(query) {
  const filter = typeof query === "string" ? query.trim().toLowerCase() : "";
  if (filter) return searchCatalog(filter);
  const matches = [...hidden.values()];
  const intro = `The Persona tools: ${(names || []).join(", ")}.`;
  const details = matches.map(toolDetail);
  const full = details.length ? `${intro}\n\nNot in your tool list (call them through ${DISPATCH}):\n${details.join("\n")}` : intro;
  if (catalogFits(full)) return full;

  let text = 'Deferred Persona tools. Use query with a tool name or keyword to narrow the list and see arguments. * marks required parameters.';
  const groups = Map.groupBy(matches, (tool) => tool.name.split("_", 1)[0]);
  const more = "\nMore tools match. Narrow the query to see them.";
  for (const [group, tools] of groups) {
    let separator = `\n${group}: `;
    for (const tool of tools) {
      const name = tool.name;
      if (!catalogFits(text + separator + name + more)) return text + more;
      text += separator + name;
      separator = ", ";
    }
  }
  return text;
}

function parse(line) {
  try {
    return JSON.parse(line);
  } catch {
    return null;
  }
}

// Client -> upstream.
createInterface({ input: process.stdin, crlfDelay: 1 / 0 }).on("line", (line) => {
  if (closing) return;
  const msg = parse(line);
  if (msg?.method && Object.hasOwn(msg, "id")) {
    if (msg.method === "tools/list") pendingLists.add(msg.id);
    else pendingLists.delete(msg.id);
    pendingDispatch.delete(msg.id);
  }
  // Legacy proxy-side dispatcher: rewrite persona_call into the named original tool.
  if (msg?.method === "tools/call" && msg.params?.name === DISPATCH) {
    const { name, arguments: input, query } = msg.params.arguments || {};
    if (!name) {
      const text = dispatchCatalog(query);
      send({ jsonrpc: "2.0", id: msg.id, result: { content: [{ type: "text", text }] } });
      return;
    }
    if (hidden.has(name)) {
      const extra = Object.keys(msg.params.arguments).filter((key) => !["name", "arguments", "query"].includes(key)).sort();
      const schema = hidden.get(name).inputSchema;
      if (extra.length) {
        if (Object.hasOwn(msg, "id")) {
          const hint = parameterHint(schema);
          const message = `${DISPATCH}: unexpected top-level keys ${JSON.stringify(extra.slice(0, 8))}. Nest tool parameters inside "arguments".` + (hint ? `\n${hint}` : "");
          send({ jsonrpc: "2.0", id: msg.id, error: { code: -32602, message } });
        }
        return;
      }
      if (Object.hasOwn(msg, "id")) pendingDispatch.set(msg.id, schema);
    }
    line = JSON.stringify({ ...msg, params: { ...msg.params, name, arguments: input || {} } });
  }
  child.stdin.write(line + "\n");
});

// Upstream -> client.
createInterface({ input: child.stdout, crlfDelay: 1 / 0 }).on("line", (line) => {
  if (closing) return;
  const msg = parse(line);
  const response = msg && !Object.hasOwn(msg, "method") && Object.hasOwn(msg, "id") &&
    (Object.hasOwn(msg, "result") || Object.hasOwn(msg, "error"));
  if (response && pendingDispatch.has(msg.id)) {
    const schema = pendingDispatch.get(msg.id);
    pendingDispatch.delete(msg.id);
    // MCP tool results carry plain text for argument errors on older servers.
    if (msg.error?.code === -32602 || msg.result?.isError) {
      const hint = parameterHint(schema);
      if (hint && msg.error?.code === -32602) {
        msg.error.message += "\n" + hint;
        line = JSON.stringify(msg);
      } else if (hint && Array.isArray(msg.result?.content)) {
        const block = msg.result.content.findLast((item) => item?.type === "text" && typeof item.text === "string");
        if (block) {
          block.text += "\n" + hint;
          line = JSON.stringify(msg);
        }
      }
    }
  }
  if (response && pendingLists.delete(msg.id)) {
    const tools = msg.result?.tools;
    if (msg.error || !Array.isArray(tools)) {
      reportDiscovery("discovery_failed");
    } else if (!tools.length) {
      hidden.clear();
      names = [];
      reportDiscovery("empty_catalog");
    } else {
        names = tools.map((t) => t.name);
        const all = tools.map((tool) => ({ ...tool, inputSchema: agyInputSchema(tool.inputSchema) }));
        const kept = new Set();
        const advertised = [];
        if (AGENT_MODE) {
          const core = [];
          const overflow = [];
          let budget = DISPATCH_SIZE + 256;
          all.forEach((t, i) => {
            if (size(t) > DISPATCH_SIZE) (AGENT_CORE.test(t.name) ? core : overflow).push(i);
          });
          for (const i of core.length ? core : overflow) {
            const w = size(all[i]) + 256;
            if (budget + w <= AGENT_BUDGET) {
              kept.add(i);
              budget += w;
              advertised.push(all[i]);
            }
          }
        } else {
          const alwaysLoaded = (t) => t._meta?.["anthropic/alwaysLoad"] === true;
          const hasAlways = tools.some(alwaysLoaded);
          const mixed = hasAlways && !tools.every(alwaysLoaded);
          const cap = mixed ? ASST_BUDGET : AGENT_BUDGET;
          const isLeader = mixed
            ? all.some((tool) => tool.name === "leader_progress" && alwaysLoaded(tool))
            : all.some((tool) => /^(task_review|leader_progress)$/.test(tool.name));
          const priority = isLeader ? LEADER_PRIORITY : mixed ? [] : ["task_plan"];
          const gate = [];
          const preferred = [];
          const core = [];
          const hot = [];
          const rest = [];
          let budget = DISPATCH_SIZE + 256;
          all.forEach((t, i) => {
            if (size(t) > DISPATCH_SIZE && (!hasAlways || alwaysLoaded(t))) {
              if (priority.includes(t.name)) preferred.push(i);
              else (ASST_GATE.test(t.name) ? gate : ASST_CORE.test(t.name) ? core : ASST_HOT.test(t.name) ? hot : rest).push(i);
            }
          });
          // Reserve essential tools before optional helpers, even when a smaller dispatcher admits more helpers.
          hot.sort((x, y) => Number(ASST_HELPER.test(all[x].name)) - Number(ASST_HELPER.test(all[y].name)) || size(all[x]) - size(all[y]));
          preferred.sort((left, right) => priority.indexOf(all[left].name) - priority.indexOf(all[right].name));
          for (const i of [...gate, ...preferred, ...core, ...hot, ...rest]) {
            const w = size(all[i]) + 256;
            if (budget + w <= cap) {
              kept.add(i);
              budget += w;
            }
          }
          all.forEach((t, i) => {
            if (kept.has(i)) advertised.push(t);
          });
        }
        hidden = new Map(tools.filter((_, i) => !kept.has(i)).map((tool) => [tool.name, tool]));
        line = JSON.stringify({ ...msg, result: { ...msg.result, tools: [...advertised, DISPATCH_TOOL] } });
        reportDiscovery(process.pid);
    }
  }
  process.stdout.write(line + "\n");
});
