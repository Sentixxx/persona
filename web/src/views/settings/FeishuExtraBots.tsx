// Settings › Connectors › Lark bot › Other bots (docs/extensions/bots.md, "Extra bots"): more Lark apps, each answering
// for one project's lead. A row per bot with its state; pressing it opens the bot's own editor (name, lead, credentials,
// pairing, on / off, delete). Every change goes to the hub at once and the section shows what the hub answered.
import { useCallback, useEffect, useState } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import {
  createExtraBot, deleteExtraBot, EXTRA_BOTS_MAX, extraBotSummary, extraBotTone, GENERAL_LEAD, listExtraBots, livePairingOf,
  pairExtraBot, testExtraBot, unpairExtraBot, updateExtraBot, type ExtraBot, type ExtraBotInput,
} from "../../lib/feishu-extra-bots";
import { listProjects, type ProjectRecord } from "../../lib/projects";
import { liveProjects } from "../../modules/projects/project-pools";
import { pairingLeft } from "../../lib/feishu-bot";
import type { ScopedAssistantClient } from "../../lib/scoped-assistant-api";
import { Button, copyText, cx, IconButton, Spinner, toast } from "../../ui/atoms";
import { Group, Row, Switch, settingsInputClass } from "./SettingsParts";

const dotClass = { green: "bg-green", red: "bg-red", orange: "bg-orange" } as const;

/** The leads a bot may answer for: the general lead first, then the live projects by name. */
function leadChoices(projects: readonly ProjectRecord[]): { id: string; name: string }[] {
  const live = liveProjects(projects).map((p) => ({ id: p.id, name: p.name || p.id }));
  live.sort((a, b) => a.name.localeCompare(b.name));
  return [{ id: GENERAL_LEAD, name: t("settings-feishuextra.general_lead") }, ...live];
}

function leadName(id: string, choices: { id: string; name: string }[]): string {
  return choices.find((c) => c.id === id)?.name ?? t("settings-feishuextra.lead_missing");
}

export function FeishuExtraBots({ client }: { client?: ScopedAssistantClient }) {
  const [bots, setBots] = useState<ExtraBot[] | null>(null);
  const [leads, setLeads] = useState<{ id: string; name: string }[]>([]);
  const [error, setError] = useState("");
  const [open, setOpen] = useState<string | "new" | null>(null);

  const load = useCallback(async () => {
    try {
      // The projects of the assistant this page shows, as the bots are: the sidebar's choice may be another one.
      const projects = client
        ? client.read<{ projects?: ProjectRecord[] }>("/projects").then((r) => r.projects ?? [], () => [] as ProjectRecord[])
        : listProjects().catch(() => [] as ProjectRecord[]);
      const [list, projectList] = await Promise.all([listExtraBots(client), projects]);
      setBots(list);
      setLeads(leadChoices(projectList));
      setError("");
    } catch (e) {
      if (e instanceof ApiError && e.status === 404) {
        setBots(null);
        setError("");
        return;
      }
      setError(t("settings-feishuextra.load_failed", { error: errorText(e) }));
    }
  }, [client]);

  useEffect(() => {
    void load();
    const timer = setInterval(() => void load(), 5000);
    return () => clearInterval(timer);
  }, [load]);

  // A hub without extra bots answers 404: the section stays out of the way.
  if (bots === null && !error) return null;

  const full = (bots?.length ?? 0) >= EXTRA_BOTS_MAX;
  return (
    <Group
      title={t("settings-feishuextra.title")}
      footer={t("settings-feishuextra.footer")}
      right={
        <Button tone="quiet" icon="plus" disabled={full || open === "new"} onClick={() => setOpen("new")}>
          {t("settings-feishuextra.add")}
        </Button>
      }
    >
      {error && <p role="alert" className="px-4 py-2.5 text-[12px] break-words text-red">{error}</p>}
      {bots?.length === 0 && open !== "new" && <p className="px-4 py-3 text-[12.5px] text-ink-3">{t("settings-feishuextra.empty")}</p>}
      {bots?.map((b) =>
        open === b.id ? (
          <ExtraBotEditor key={b.id} bot={b} leads={leads} client={client} onClose={() => setOpen(null)} onChanged={load} />
        ) : (
          <ExtraBotRow key={b.id} bot={b} lead={leadName(b.project, leads)} onOpen={() => setOpen(b.id)} />
        ),
      )}
      {open === "new" && <ExtraBotEditor leads={leads} client={client} onClose={() => setOpen(null)} onChanged={load} onCreated={(id) => setOpen(id)} />}
    </Group>
  );
}

function ExtraBotRow({ bot, lead, onOpen }: { bot: ExtraBot; lead: string; onOpen: () => void }) {
  const tone = extraBotTone(bot);
  const summary = extraBotSummary(bot);
  return (
    <button type="button" onClick={onOpen} className="flex w-full items-center gap-3 px-4 py-2.5 text-left hover:bg-fill-hover">
      <span className={cx("size-1.5 shrink-0 rounded-full", tone ? dotClass[tone] : "bg-line-strong")} />
      <span className="min-w-0 flex-1">
        <span className="block truncate text-[13px] font-medium text-ink">{bot.name || bot.bot?.name || bot.app_id}</span>
        <span className="block truncate text-[11.5px] text-ink-3" title={summary}>
          {t("settings-feishuextra.row_detail", { lead, state: summary })}
        </span>
      </span>
    </button>
  );
}

function ExtraBotEditor({ bot, leads, client, onClose, onChanged, onCreated }: {
  bot?: ExtraBot;
  leads: { id: string; name: string }[];
  client?: ScopedAssistantClient;
  onClose: () => void;
  onChanged: () => Promise<void>;
  onCreated?: (id: string) => void;
}) {
  const [name, setName] = useState(bot?.name ?? "");
  const [project, setProject] = useState(bot?.project ?? GENERAL_LEAD);
  const [appID, setAppID] = useState(bot?.app_id ?? "");
  const [secret, setSecret] = useState("");
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [now, setNow] = useState(Date.now());
  const pairing = bot ? livePairingOf(bot, now) : null;

  useEffect(() => {
    if (!pairing) return;
    const tick = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(tick);
  }, [pairing]);

  const act = async (what: string, call: () => Promise<unknown>, done?: string) => {
    setSaving(true);
    try {
      const out = await call();
      setError("");
      if (done) toast(done, "ok");
      await onChanged();
      return out;
    } catch (e) {
      setError(t("settings-feishuextra.error_with", { what, error: errorText(e) }));
      return undefined;
    } finally {
      setSaving(false);
    }
  };

  const save = async () => {
    const input: ExtraBotInput = { name: name.trim(), project };
    if (!bot || appID.trim() !== bot.app_id) input.app_id = appID.trim();
    if (secret) input.app_secret = secret;
    if (bot) {
      const ok = await act(t("settings-feishuextra.save_failed"), () => updateExtraBot(bot.id, input, client), t("settings-feishuextra.saved"));
      if (ok) setSecret("");
      return;
    }
    const created = (await act(t("settings-feishuextra.create_failed"), () => createExtraBot({ ...input, enabled: true }, client), t("settings-feishuextra.created"))) as ExtraBot | undefined;
    if (created) onCreated?.(created.id);
  };

  const dirty = !bot || name.trim() !== bot.name || project !== bot.project || appID.trim() !== bot.app_id || !!secret;
  const canSave = !!name.trim() && !!appID.trim() && (!!bot?.has_secret || !!secret) && dirty && !saving;

  return (
    <div className="border-y border-line bg-fill/40">
      <div className="flex items-center gap-2 px-4 pt-3 pb-1">
        <span className="min-w-0 flex-1 truncate text-[13px] font-medium text-ink">{bot ? bot.name || bot.app_id : t("settings-feishuextra.new_title")}</span>
        {saving && <Spinner />}
        <IconButton icon="x" label={t("common.close")} onClick={onClose} />
      </div>
      {bot && (
        <>
          <Row label={t("settings-feishuextra.state")} wrapValue>{extraBotSummary(bot)}</Row>
          <Row label={t("settings-feishuextra.enable")}>
            <Switch on={bot.enabled} disabled={saving} label={t("settings-feishuextra.enable")}
              onChange={(on) => void act(t("settings-feishuextra.save_failed"), () => updateExtraBot(bot.id, { enabled: on }, client))} />
          </Row>
        </>
      )}
      <Row label={t("settings-feishuextra.name")}>
        <input className={settingsInputClass} value={name} maxLength={40} placeholder={t("settings-feishuextra.name_placeholder")} onChange={(e) => setName(e.target.value)} />
      </Row>
      <Row label={t("settings-feishuextra.lead")} hint={t("settings-feishuextra.lead_hint")}>
        <select className={settingsInputClass} value={project} onChange={(e) => setProject(e.target.value)}>
          {!leads.some((l) => l.id === project) && <option value={project}>{t("settings-feishuextra.lead_missing")}</option>}
          {leads.map((l) => <option key={l.id} value={l.id}>{l.name}</option>)}
        </select>
      </Row>
      <Row label="App ID" mono>
        <input className={settingsInputClass} value={appID} spellCheck={false} placeholder="cli_…" onChange={(e) => setAppID(e.target.value)} />
      </Row>
      <Row label="App Secret" hint={bot?.has_secret ? t("settings-feishuextra.secret_kept") : undefined}>
        <input className={settingsInputClass} type="password" autoComplete="new-password" value={secret} placeholder={bot?.has_secret ? "••••••••" : ""} onChange={(e) => setSecret(e.target.value)} />
      </Row>
      {bot && bot.app_id !== appID.trim() && bot.owner && <p className="px-4 py-1 text-[11.5px] text-orange">{t("settings-feishuextra.app_change_unpairs")}</p>}
      <div className="flex justify-end gap-2 px-4 py-2.5">
        {bot && <Button icon="retry" disabled={saving || !bot.has_secret || dirty} title={dirty ? t("settings-feishuextra.test_save_first") : undefined} onClick={() => void act(t("settings-feishuextra.test_failed"), () => testExtraBot(bot.id, client), t("settings-feishuextra.test_ok"))}>{t("settings-feishuextra.test")}</Button>}
        <Button tone="accent" disabled={!canSave} onClick={() => void save()}>{bot ? t("settings-feishuextra.save") : t("settings-feishuextra.create")}</Button>
      </div>

      {bot?.has_secret && (
        <div className="border-t border-line">
          {bot.owner ? (
            <div className="flex items-center gap-2 px-4 py-2.5">
              <span className="min-w-0 flex-1 truncate text-[12.5px] text-ink-2">{t("settings-feishuextra.paired_with", { name: bot.owner.name || t("settings-feishuextra.lark_user") })}</span>
              <Button tone="quiet" icon="x" disabled={saving} className="text-red enabled:hover:text-red"
                onClick={() => void act(t("settings-feishuextra.unpair_failed"), () => unpairExtraBot(bot.id, client), t("settings-feishuextra.unpaired"))}>
                {t("settings-feishuextra.unpair")}
              </Button>
            </div>
          ) : pairing ? (
            <div className="flex items-end gap-3 px-4 py-3">
              <div className="min-w-0 flex-1">
                <div className="text-[12px] text-ink-3">{t("settings-feishuextra.pair_code_prompt")}</div>
                <div className="mt-1 font-mono text-[24px] font-semibold tracking-[0.12em] text-ink tabular-nums select-all">{pairing.code}</div>
                <div className="mt-0.5 text-[11.5px] text-ink-3 tabular-nums">{pairingLeft(pairing.expiresAt, now)}</div>
              </div>
              <Button icon="copy" onClick={() => void copyText(pairing.code).then(() => toast(t("settings-feishuextra.code_copied"), "ok"))}>{t("settings-feishuextra.copy_code")}</Button>
            </div>
          ) : (
            <div className="flex items-center gap-2 px-4 py-2.5">
              <span className="min-w-0 flex-1 text-[12px] text-ink-3">{bot.enabled ? t("settings-feishuextra.pair_hint") : t("settings-feishuextra.pair_enable_first")}</span>
              <Button tone="accent" icon="link" disabled={saving || !bot.enabled}
                onClick={() => void act(t("settings-feishuextra.pair_failed"), () => pairExtraBot(bot.id, client))}>
                {t("settings-feishuextra.pair")}
              </Button>
            </div>
          )}
        </div>
      )}

      {bot && (
        <div className="flex items-center justify-end gap-2 border-t border-line px-4 py-2.5">
          {confirmDelete ? (
            <>
              <span className="min-w-0 flex-1 text-[12px] leading-snug text-ink-2">{t("settings-feishuextra.delete_confirm")}</span>
              <Button tone="quiet" onClick={() => setConfirmDelete(false)}>{t("common.cancel")}</Button>
              <Button tone="danger" busy={saving} onClick={() => void act(t("settings-feishuextra.delete_failed"), () => deleteExtraBot(bot.id, client).then(() => true), t("settings-feishuextra.deleted")).then((ok) => ok && onClose())}>
                {t("settings-feishuextra.delete")}
              </Button>
            </>
          ) : (
            <Button tone="quiet" icon="trash" className="text-red enabled:hover:text-red" onClick={() => setConfirmDelete(true)}>{t("settings-feishuextra.delete")}</Button>
          )}
        </div>
      )}
      {error && <p role="alert" className="px-4 pb-2.5 text-[12px] break-words text-red">{error}</p>}
    </div>
  );
}
