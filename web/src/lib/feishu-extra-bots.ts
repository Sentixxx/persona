// Settings › Connectors › Lark bot › Other bots (docs/extensions/bots.md, "Extra bots"): each one is a Lark app of its
// own, bound to one project's lead (or the general lead, "unsorted"). The owner's private chat with it, and the owner's
// @mentions of it in a group, go to that lead's conversation; the lead's answer comes back through the same bot.
// Pure helpers and the hub calls here; the section is views/settings/FeishuExtraBots.tsx.
import { t } from "../i18n";
import { api } from "./api";
import type { ScopedAssistantClient } from "./scoped-assistant-api";

/** The general lead's binding: the conversation that takes what belongs to no project. */
export const GENERAL_LEAD = "unsorted";

/** How many extra bots a hub keeps at most. */
export const EXTRA_BOTS_MAX = 10;

export type ExtraBotState = "off" | "connecting" | "connected" | "error";

export interface ExtraBot {
  id: string;
  name: string;
  enabled: boolean;
  app_id: string;
  domain?: string;
  /** A project id, or GENERAL_LEAD. */
  project: string;
  has_secret: boolean;
  owner: { name?: string; at?: string } | null;
  pairing: { code: string; expires: string } | null;
  status: { state: ExtraBotState; error?: string; connected_at?: string | null; last_event_at?: string | null };
  bot: { name?: string; open_id?: string } | null;
}

export interface ExtraBotInput {
  name?: string;
  app_id?: string;
  /** Absent keeps the stored secret. */
  app_secret?: string;
  domain?: string;
  project?: string;
  enabled?: boolean;
}

const base = "/bots/feishu/extra";
const call = (client?: ScopedAssistantClient) => client?.request ?? api;

export const listExtraBots = (client?: ScopedAssistantClient) =>
  call(client)<{ bots?: ExtraBot[] }>(base).then((r) => r.bots ?? []);
export const createExtraBot = (input: ExtraBotInput, client?: ScopedAssistantClient) =>
  call(client)<ExtraBot>(base, { method: "POST", json: input });
export const updateExtraBot = (id: string, input: ExtraBotInput, client?: ScopedAssistantClient) =>
  call(client)<ExtraBot>(`${base}/${encodeURIComponent(id)}`, { method: "PUT", json: input });
export const deleteExtraBot = (id: string, client?: ScopedAssistantClient) =>
  call(client)<unknown>(`${base}/${encodeURIComponent(id)}`, { method: "DELETE" });
export const testExtraBot = (id: string, client?: ScopedAssistantClient) =>
  call(client)<{ ok: boolean; bot_name?: string }>(`${base}/${encodeURIComponent(id)}/test`, { method: "POST" });
export const pairExtraBot = (id: string, client?: ScopedAssistantClient) =>
  call(client)<{ code: string; expires: string }>(`${base}/${encodeURIComponent(id)}/pair`, { method: "POST" });
export const unpairExtraBot = (id: string, client?: ScopedAssistantClient) =>
  call(client)<unknown>(`${base}/${encodeURIComponent(id)}/owner`, { method: "DELETE" });

/** The dot's tone for a bot's state: off reads as idle. */
export function extraBotTone(b: ExtraBot): "green" | "orange" | "red" | undefined {
  if (!b.enabled) return undefined;
  switch (b.status?.state) {
    case "connected":
      return b.owner ? "green" : "orange";
    case "connecting":
      return "orange";
    case "error":
      return "red";
    default:
      return undefined;
  }
}

/** One line on what the bot is doing now, for its row. */
export function extraBotSummary(b: ExtraBot): string {
  if (!b.enabled) return t("lib-feishu-extra-bots.state_off");
  if (!b.has_secret) return t("lib-feishu-extra-bots.state_no_secret");
  switch (b.status?.state) {
    case "connected":
      return b.owner ? t("lib-feishu-extra-bots.state_ready") : t("lib-feishu-extra-bots.state_unpaired");
    case "connecting":
      return t("lib-feishu-extra-bots.state_connecting");
    case "error":
      return b.status.error ? t("lib-feishu-extra-bots.state_error_with", { error: b.status.error }) : t("lib-feishu-extra-bots.state_error");
    default:
      return t("lib-feishu-extra-bots.state_off");
  }
}

/** A pairing code still good at now, or null. */
export function livePairingOf(b: ExtraBot, now = Date.now()): { code: string; expiresAt: number } | null {
  if (!b.pairing?.code) return null;
  const expiresAt = Date.parse(b.pairing.expires);
  return Number.isFinite(expiresAt) && expiresAt > now ? { code: b.pairing.code, expiresAt } : null;
}
