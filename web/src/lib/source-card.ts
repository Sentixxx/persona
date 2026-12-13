import type { MessageSource } from "./types";
import { supervisionWords } from "./injected";

export interface RoutedCardData {
  kind: "routed_card";
  source: string;
  supervisory: boolean;
  interactionId: string;
  cardKind: string;
  machine?: string;
  sessionId?: string;
  tool?: string;
  summary?: string;
  targetMachine?: string;
  targetSessionId?: string;
  todoId?: string;
}

export interface A2ACardData {
  kind: "a2a";
  taskId: string;
  sender: string;
  machine?: string;
  sessionId?: string;
  state: string;
  body: string;
}

export type NoticeVariant = "spawn_notice" | "task_ended" | "relay_refused" | "pr_followup" | "chat_reply";

export interface NoticeCardData {
  kind: "notice";
  variant: NoticeVariant;
  title: string;
  subtitle?: string;
  body?: string;
  status?: string;
  tone?: "ok" | "warn" | "danger" | "neutral";
  conversationId?: string;
  todoId?: string;
  url?: string;
}

export interface SupervisionEntryData {
  title: string;
  todoId?: string;
  signal: string;
  status: string;
  machine?: string;
  sessionId?: string;
  link?: string;
  originTitle?: string;
  originId?: string;
  body?: string;
}

export interface SupervisionCardData {
  kind: "supervision";
  count: number;
  entries: SupervisionEntryData[];
}

export interface ConversationCardData {
  kind: "conversation";
  conversationId?: string;
  title: string;
  body: string;
}

export type SourceCardData =
  | RoutedCardData
  | A2ACardData
  | NoticeCardData
  | SupervisionCardData
  | ConversationCardData;

// --- 1. Routed internal card (server/internal/prompts/assistant/routed_card.md) ---

const ROUTED_NON_OWNER = [
  /^请审核这张内部卡片\s*[（(]([a-z0-9_-]+)[）)]。$/u, // i18n-ignore: canonical server prompt template
  /^この内部カード\s*[（(]([a-z0-9_-]+)[）)]を審査してください。$/u, // i18n-ignore: canonical server prompt template
  /^Non-owner card \(([a-z0-9_-]+)\) routed to you for a decision\.$/u, // i18n-ignore: canonical server prompt template
];
const ROUTED_SUPERVISORY = /^Card \(([a-z0-9_-]+)\) routed to you for a decision\.$/u; // i18n-ignore: canonical server prompt template

const ANSWER_TRAILER = [
  /^调用 interaction_answer[，,]/u, // i18n-ignore: canonical server prompt template
  /^以下のカード発信元の/u, // i18n-ignore: canonical server prompt template
  /^Call interaction_answer\b/u, // i18n-ignore: canonical server prompt template
  /^\{"interaction_id":/u,
];

const OUTBOUND_PRIVACY = [
  /^请核实发起请求的对话是否已获授权/u, // i18n-ignore: canonical server prompt template
  /^発信元の会話に、担当する対象Agentへ作業を委任する権限があるか確認してください。/u, // i18n-ignore: canonical server prompt template
  /^Review whether the caller is authorized to delegate to the owned target Agent\./u, // i18n-ignore: canonical server prompt template
];
const OUTBOUND_TARGET = /^(?:目标 Agent|Target Agent|対象Agent)\s+machine="([^"]*)"\s+session_id="([^"]*)"$/u; // i18n-ignore: canonical server prompt template
const OUTBOUND_TODO = /^(?:进行中的待办|Open to-do|進行中のTo-do)\s+todo_id="([^"]*)"/u; // i18n-ignore: canonical server prompt template
const OUTBOUND_NO_TODO = [
  /^尚未核实进行中的待办授权。$/u, // i18n-ignore: canonical server prompt template
  /^進行中のTo-doによる委任権限は確認できていません。$/u, // i18n-ignore: canonical server prompt template
  /^Open to-do authorization could not be verified\.$/u, // i18n-ignore: canonical server prompt template
];

function parseMetaLine(line: string): Record<string, string> | null {
  const tokens = line.trim().split(/\s+/);
  if (tokens.length < 2) return null;
  const out: Record<string, string> = {};
  for (const tok of tokens) {
    const eq = tok.indexOf("=");
    if (eq <= 0 || eq === tok.length - 1) return null;
    const key = tok.slice(0, eq);
    if (!/^[a-z_]+$/.test(key)) return null;
    out[key] = tok.slice(eq + 1);
  }
  if (!out.interaction_id || !out.kind) return null;
  return out;
}

export function parseRoutedCard(raw: string): RoutedCardData | null {
  const lines = raw.trim().split(/\r?\n/);
  if (lines.length < 2) return null;
  let source = "";
  let supervisory = false;
  const sup = ROUTED_SUPERVISORY.exec(lines[0].trim());
  if (sup) {
    source = sup[1];
    supervisory = true;
  } else {
    for (const re of ROUTED_NON_OWNER) {
      const m = re.exec(lines[0].trim());
      if (m) {
        source = m[1];
        break;
      }
    }
  }
  if (!source) return null;
  const meta = parseMetaLine(lines[1]);
  if (!meta) return null;

  const info: RoutedCardData = {
    kind: "routed_card",
    source,
    supervisory,
    interactionId: meta.interaction_id,
    cardKind: meta.kind,
    ...(meta.machine ? { machine: meta.machine } : {}),
    ...(meta.session_id ? { sessionId: meta.session_id } : {}),
    ...(meta.tool ? { tool: meta.tool } : {}),
  };

  const summaryLines: string[] = [];
  for (let i = 2; i < lines.length; i++) {
    const line = lines[i].trim();
    if (!line) continue;
    if (ANSWER_TRAILER.some((re) => re.test(line))) break;
    const target = OUTBOUND_TARGET.exec(line);
    if (target) {
      if (target[1]) info.targetMachine = target[1];
      if (target[2]) info.targetSessionId = target[2];
      continue;
    }
    const todo = OUTBOUND_TODO.exec(line);
    if (todo) {
      if (todo[1]) info.todoId = todo[1];
      continue;
    }
    if (OUTBOUND_PRIVACY.some((re) => re.test(line)) || OUTBOUND_NO_TODO.some((re) => re.test(line))) continue;
    summaryLines.push(line);
  }
  if (summaryLines.length > 0) info.summary = summaryLines.join("\n");
  return info;
}

// --- 2. A2A cross-session task message (a2a_delivery.go / RenderA2AMessage) ---

const A2A_HEADERS = [
  /^Persona A2A 任务 (\S+) 来自 ([^，]+)，状态为 ([a-z_]+)。$/u, // i18n-ignore: canonical server prompt template
  /^Persona A2A task (\S+) from (.+?) \(state: ([a-z_]+)\)\.$/u, // i18n-ignore: canonical server prompt template
  /^Persona A2A タスク (\S+)（送信元:\s*([^、]+)、状態:\s*([a-z_]+)）。$/u, // i18n-ignore: canonical server prompt template
];

const A2A_BOILERPLATE = [
  /^这是会话间的消息。/u, // i18n-ignore: canonical server prompt template
  /^用任务 ID 调用 a2a_report/u, // i18n-ignore: canonical server prompt template
  /^如果当前工具没有集成 Persona MCP/u, // i18n-ignore: canonical server prompt template
  /^如果无法调用工具/u, // i18n-ignore: canonical server prompt template
  /^This is an inter-session message\./u, // i18n-ignore: canonical server prompt template
  /^Call a2a_report with this task ID/u, // i18n-ignore: canonical server prompt template
  /^Use .*personad tool/u, // i18n-ignore: canonical server prompt template
  /^If the current tool does not have Persona MCP/u, // i18n-ignore: canonical server prompt template
  /^If you cannot call tools/u, // i18n-ignore: canonical server prompt template
  /^これはセッション間のメッセージです。/u, // i18n-ignore: canonical server prompt template
  /^このタスク ID で a2a_report/u, // i18n-ignore: canonical server prompt template
  /^現在のツールに Persona MCP/u, // i18n-ignore: canonical server prompt template
  /^ツールを呼び出せない場合/u, // i18n-ignore: canonical server prompt template
];

export function parseA2AMessage(raw: string): A2ACardData | null {
  const lines = raw.trim().split(/\r?\n/);
  if (lines.length === 0) return null;
  let match: RegExpExecArray | null = null;
  for (const re of A2A_HEADERS) {
    match = re.exec(lines[0].trim());
    if (match) break;
  }
  if (!match) return null;
  const [, taskId, senderRaw, state] = match;
  const sender = senderRaw.trim();
  const slash = sender.indexOf("/");
  const machine = slash > 0 ? sender.slice(0, slash) : undefined;
  const sessionId = slash > 0 && slash < sender.length - 1 ? sender.slice(slash + 1) : undefined;

  let bodyStart = 1;
  while (bodyStart < lines.length) {
    const trimmed = lines[bodyStart].trim();
    if (!trimmed || A2A_BOILERPLATE.some((re) => re.test(trimmed))) {
      bodyStart++;
      continue;
    }
    break;
  }
  const body = lines.slice(bodyStart).join("\n").trim();
  return {
    kind: "a2a",
    taskId,
    sender,
    ...(machine ? { machine } : {}),
    ...(sessionId ? { sessionId } : {}),
    state,
    body,
  };
}

// --- 3. Persona system notices (spawn_notice, task_ended, relay_refused, pr_followup, chat_reply) ---

const NOTICE_TAIL_MARKER = [
  /^（这是 Persona 的通知/u, // i18n-ignore: canonical server prompt template
  /^\(This is a notice from Persona/u, // i18n-ignore: canonical server prompt template
  /^（これは Persona からの通知/u, // i18n-ignore: canonical server prompt template
  /^任务保持已关单/u, // i18n-ignore: canonical server prompt template
  /^The task stays closed/u, // i18n-ignore: canonical server prompt template
  /^タスクはクローズ済みのまま/u, // i18n-ignore: canonical server prompt template
];

const SPAWN_NOTICE = /^🔔 你用 conversation_new 开的对话「(.+?)」[（(]([^）)]+)[）)](.+?)。$/u; // i18n-ignore: canonical server prompt template
const TASK_ENDED = /^🔔 这段对话派出去的任务「(.+?)」(已验收，结束了|已取消)(?:：(\S+)|[（(]([^）)]+)[）)])?$/u; // i18n-ignore: canonical server prompt template
const RELAY_REFUSED = /^🔔 你用 conversation_send 发给对话「(.+?)」[（(]([^）)]+)[）)]的消息没有送到：(.+)$/u; // i18n-ignore: canonical server prompt template
const PR_FOLLOWUP_ZH = /^([✅⌧⚠️🔁])\s*已关单任务「(.+?)」的交付 PR ([^：]+)：(\S+)$/u; // i18n-ignore: canonical server prompt template
const PR_FOLLOWUP_EN = /^([✅⌧⚠️🔁])\s*The delivery PR for the closed task "(.+?)" ([^:]+):\s*(\S+)$/u; // i18n-ignore: canonical server prompt template
const PR_FOLLOWUP_JA = /^([✅⌧⚠️🔁])\s*クローズ済みタスク「(.+?)」の交付 PR ([^：]+)：(\S+)$/u; // i18n-ignore: canonical server prompt template

const CHAT_REPLY_ZH = /^（Persona 转来，不是用户的消息）你在 (.+?) 以用户的身份在(群「(.+?)」|和 (.+?) 的私聊)里发过消息，之后那里有 (\d+) 条别人的新消息(?:，最新一条是 (.+?) 发的)?/u; // i18n-ignore: canonical server prompt template
const CHAT_REPLY_EN = /^\(Relayed by Persona, not a message from the user\) At (.+?) you wrote as the user in (the group "(.+?)"|the direct chat with (.+?))\. Since then (\d+) new messages? from others came in there(?:; the newest is from ([^.(]+))?/u; // i18n-ignore: canonical server prompt template

function stripNoticeTail(lines: string[]): string[] {
  const out: string[] = [];
  for (const line of lines) {
    if (NOTICE_TAIL_MARKER.some((re) => re.test(line.trim()))) break;
    out.push(line);
  }
  return out;
}

export function parseNoticeMessage(raw: string): NoticeCardData | null {
  const trimmed = raw.trim();
  const lines = trimmed.split(/\r?\n/);
  const first = lines[0]?.trim() ?? "";

  const spawn = SPAWN_NOTICE.exec(first);
  if (spawn) {
    const [, title, conversationId, statusText] = spawn;
    const failed = statusText.includes("出错");
    let url: string | undefined;
    const bodyLines: string[] = [];
    for (const line of stripNoticeTail(lines.slice(1))) {
      const t = line.trim();
      if (!t) continue;
      if (t.startsWith("链接：")) {
        url = t.slice(3).trim();
        continue;
      }
      bodyLines.push(t);
    }
    return {
      kind: "notice",
      variant: "spawn_notice",
      title,
      status: statusText,
      tone: failed ? "danger" : "warn",
      conversationId,
      ...(url ? { url } : {}),
      ...(bodyLines.length > 0 ? { body: bodyLines.join("\n") } : {}),
    };
  }

  const ended = TASK_ENDED.exec(first);
  if (ended) {
    const [, title, verdict, link, todoId] = ended;
    const accepted = verdict.includes("验收");
    const bodyLines = stripNoticeTail(lines.slice(1)).map((l) => l.trim()).filter(Boolean);
    const linkTodo = link ? /[?&]id=([^&#]+)/.exec(link)?.[1] : undefined;
    return {
      kind: "notice",
      variant: "task_ended",
      title,
      status: accepted ? "已验收" : "已取消",
      tone: accepted ? "ok" : "neutral",
      ...(todoId || linkTodo ? { todoId: todoId || linkTodo } : {}),
      ...(link ? { url: link } : {}),
      ...(bodyLines.length > 0 ? { body: bodyLines.join("\n") } : {}),
    };
  }

  const refused = RELAY_REFUSED.exec(first);
  if (refused) {
    const [, title, conversationId, reason] = refused;
    const bodyLines = stripNoticeTail(lines.slice(1)).map((l) => l.trim()).filter(Boolean);
    return {
      kind: "notice",
      variant: "relay_refused",
      title,
      subtitle: reason,
      tone: "danger",
      conversationId,
      ...(bodyLines.length > 0 ? { body: bodyLines.join("\n") } : {}),
    };
  }

  const pr = PR_FOLLOWUP_ZH.exec(first) ?? PR_FOLLOWUP_EN.exec(first) ?? PR_FOLLOWUP_JA.exec(first);
  if (pr) {
    const [, emoji, title, status, url] = pr;
    const tone = emoji === "✅" ? "ok" : emoji === "⚠️" ? "warn" : emoji === "⌧" ? "neutral" : "warn";
    return {
      kind: "notice",
      variant: "pr_followup",
      title,
      status: status.trim(),
      tone,
      url,
    };
  }

  const chatZh = CHAT_REPLY_ZH.exec(first);
  const chatEn = !chatZh ? CHAT_REPLY_EN.exec(first) : null;
  if (chatZh || chatEn) {
    const m = (chatZh ?? chatEn)!;
    const chatTitle = (m[3] || m[4] || "").trim();
    const count = m[5];
    const sender = m[6]?.trim();
    const quoted = /<persona-context[^>]*kind="quoted-message"[^>]*>\s*([\s\S]*?)\s*<\/persona-context>/u.exec(trimmed)?.[1]?.trim();
    return {
      kind: "notice",
      variant: "chat_reply",
      title: chatTitle,
      subtitle: sender ? `${count} 条新消息 · 最新：${sender}` : `${count} 条新消息`,
      tone: "neutral",
      ...(quoted ? { body: quoted } : {}),
    };
  }

  return null;
}

// --- 4. Supervision batch message (server/internal/prompts/assistant/supervise.md) ---

const SUPERVISE_HEADER = /^📋 督办：你派出去的任务有 (\d+) 个要你处理$/u; // i18n-ignore: canonical server prompt template
const SUPERVISE_ENTRY = /^(\d+)\.\s*(?:任务)?「(.+?)」[（(]([^）)]+)[）)]：(.*)$/u; // i18n-ignore: canonical server prompt template

const SUPERVISE_SKIP_LINE = [
  /^验收标准用 todo_get 取原文$/u, // i18n-ignore: canonical server prompt template
  /^验收标准：未记录$/u, // i18n-ignore: canonical server prompt template
  /^- 卡片 interaction_id=/u, // i18n-ignore: canonical server prompt template
];

function stripSessionSyntax(status: string): { clean: string; machine?: string; sessionId?: string } {
  let clean = status;
  let machine: string | undefined;
  let sessionId: string | undefined;
  const ms = /；在 ([^；\s]+)(?:\s+session_id=([^；\s]+))?/u.exec(clean);
  if (ms) {
    machine = ms[1];
    sessionId = ms[2];
    clean = clean.replace(ms[0], "");
  } else {
    const sOnly = /\bsession_id=([^；\s]+)/u.exec(clean);
    if (sOnly) {
      sessionId = sOnly[1];
      clean = clean.replace(sOnly[0], "");
    }
  }
  clean = clean
    .replace(/；?请尽快用 task_review 复核[^；。]*/gu, "")
    .replace(/；?立刻用 task_review 处理[^；。]*/gu, "")
    .replace(/，?请用 agent_read 读回[^；。]*/gu, "")
    .replace(/\s+/g, " ")
    .replace(/^[；，。\s]+|[；，\s]+$/g, "")
    .trim();
  return { clean, machine, sessionId };
}

export function parseSupervisionMessage(raw: string): SupervisionCardData | null {
  const lines = supervisionWords(raw).split("\n");
  const header = SUPERVISE_HEADER.exec(lines[0]?.trim() ?? "");
  if (!header) return null;

  const entries: SupervisionEntryData[] = [];
  let current: SupervisionEntryData | null = null;
  let detailLines: string[] = [];

  const flush = () => {
    if (!current) return;
    const body = detailLines.join("\n").trim();
    if (body) current.body = body;
    entries.push(current);
    current = null;
    detailLines = [];
  };

  for (let i = 1; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();
    if (!trimmed) continue;
    const entryMatch = SUPERVISE_ENTRY.exec(trimmed);
    if (entryMatch) {
      flush();
      const [, , title, metaParen, rest] = entryMatch;
      const signal = /signal=([a-z0-9_+]+)/i.exec(metaParen)?.[1] ?? "review";
      const link = /链接\s+(\S+)/u.exec(metaParen)?.[1]?.replace(/[，,）)]+$/u, "");
      const parts = metaParen.split("，").map((p) => p.trim());
      const todoId = parts[0] && !parts[0].startsWith("signal=") && !parts[0].startsWith("链接") && !parts[0].startsWith("来源对话")
        ? parts[0]
        : undefined;
      const originMatch = /来源对话：(?:「(.+?)」[（(]([^）)]+)[）)]|([^，）)]+))/u.exec(metaParen);
      const originTitle = originMatch?.[1];
      const originId = originMatch?.[2] || originMatch?.[3];
      const { clean, machine, sessionId } = stripSessionSyntax(rest);
      current = {
        title,
        ...(todoId ? { todoId } : {}),
        signal: signal.replace(/\+report$/, ""),
        status: clean,
        ...(machine ? { machine } : {}),
        ...(sessionId ? { sessionId } : {}),
        ...(link ? { link } : {}),
        ...(originTitle ? { originTitle } : {}),
        ...(originId ? { originId } : {}),
      };
      continue;
    }
    if (!current) continue;
    if (SUPERVISE_SKIP_LINE.some((re) => re.test(trimmed))) continue;
    detailLines.push(trimmed);
  }
  flush();

  if (entries.length === 0) return null;
  return {
    kind: "supervision",
    count: Number(header[1]) || entries.length,
    entries,
  };
}

// --- Unified entry point ---

export function parseSourceCard(raw: string, source?: MessageSource): SourceCardData | null {
  const routed = parseRoutedCard(raw);
  if (routed) return routed;

  const a2a = parseA2AMessage(raw);
  if (a2a) return a2a;

  const notice = parseNoticeMessage(raw);
  if (notice) return notice;

  const supervision = parseSupervisionMessage(raw);
  if (supervision) return supervision;

  if (source?.kind === "conversation" && source.conversation_id) {
    const body = raw.trim();
    if (body) {
      return {
        kind: "conversation",
        conversationId: source.conversation_id,
        title: source.title?.trim() || source.conversation_id,
        body,
      };
    }
  }

  return null;
}
