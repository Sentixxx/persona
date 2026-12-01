// Hand to AI along the bottom of an opened item (the iPhone's InboxHandOffBar, docs/assistant/inbox.md "Item actions"):
// a row of one-tap asks and Draft reply, then where it goes ("Hand to Main chat ⌄") and a field for one's own words,
// sent with ⌘ / Ctrl ↵. A chip or a send goes at once behind a toast with Undo and View for five seconds; the page
// stays. The asks and the Agents offered are the item's manager's (the item's page, #19151), else this client's own.
import { useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type RefObject } from "react";
import { errorText } from "../../lib/api";
import { handOffSourceKey, recallHandOff } from "../../lib/handoff-memory";
import { itemKey, type InboxItem } from "../../lib/inbox";
import { agentChoices, agentPath, handOffPresets, setTypedAsk, startTarget, useTypedAsk, type AgentChoice, type HandOffJob, type HandOffPreset, type HandOffTarget } from "../../lib/inbox-handoff";
import { browserStartKeys } from "../../lib/new-agent";
import { t } from "../../i18n";
import { cx, EASE, Menu, toast, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { handOffs, handOffToNewAgent, ownAgents, queueHandOff, targetName } from "./handoff-send";

const PRESET_ICONS: Record<string, IconName> = { summarize: "list", background: "search", handle: "agent" };

/** The single-key shortcut of a chip (lib/inbox-keys.ts), for its title. */
const PRESET_KEYS: Record<string, string> = { background: "B" };

/** "Look into it (B)": a button's name with its key. */
export const withKey = (label: string, key: string) => t("inbox-quick.with_key", { label, key });

// ── how far the toasts sit above the bar ─────────────────

let lift = 0;
const liftListeners = new Set<() => void>();
function setLift(px: number) {
  if (px === lift) return;
  lift = px;
  liftListeners.forEach((l) => l());
}
const subscribeLift = (l: () => void) => {
  liftListeners.add(l);
  return () => void liftListeners.delete(l);
};
const liftNow = () => lift;
const useLift = () => useSyncExternalStore(subscribeLift, liftNow, liftNow);

/** The one-tap ask the B key and a row's Look into it send: the item's "background" ask. */
export function backgroundPreset(presets: HandOffPreset[]): HandOffPreset | undefined {
  return presets.find((p) => p.id === "background");
}

/** What the page's keys do through the bar: B sends an ask to the bar's target. */
export interface BarControl {
  ask: (preset: HandOffPreset) => void;
}

export function InboxHandOffBar({ item, page, handOff, draft, field, control }: {
  item: InboxItem;
  /** The item's page read (GET /inbox/{id}): its `handoff` offers; undefined while it loads or from an older hub. */
  page: InboxItem | undefined;
  /** The asks, the target and the field: not for the assistant's own rows. */
  handOff: boolean;
  /** Draft reply's chip, when the item offers it. */
  draft?: { label: string; open: () => void };
  /** The field, for the A key. */
  field: RefObject<HTMLTextAreaElement | null>;
  control?: RefObject<BarControl | null>;
}) {
  const key = itemKey(item);
  const box = useRef<HTMLDivElement>(null);
  const presets = useMemo(() => handOffPresets(page?.handoff), [page?.handoff]);
  // where it goes: this source's last target while it is still offered (Last time), else the main chat; resolved once
  // the item's page says which Agents can take it, and again only until the user picks one
  const [picked, setPicked] = useState<{ target: HandOffTarget; lastTime: boolean; gone: boolean } | null>(null);
  const start = useMemo(() => {
    const memory = handOffSourceKey(item.source, item.mutes);
    const own = ownAgents();
    const { first, more } = agentChoices(page?.handoff, own);
    const { target, resolved } = startTarget(memory ? recallHandOff(memory) : null, [...first, ...more, ...own]);
    return { target, lastTime: Boolean(resolved?.lastTime), gone: Boolean(resolved?.gone) };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the item is its key; read again when its page comes
  }, [key, page?.handoff]);
  const at = picked ?? start;
  const target = at.target;
  const text = useTypedAsk(key);
  const pending = useSyncExternalStore(handOffs.subscribe, () => handOffs.pending(key)?.phase, () => handOffs.pending(key)?.phase);
  const sending = pending === "sending";
  const menu = useMenu();
  const keys = useMemo(() => browserStartKeys(), []);

  // the toasts sit above the bar: its height, as it changes (the field grows, the gone line comes and goes)
  useLayoutEffect(() => {
    const el = box.current;
    if (!el) return;
    setLift(el.offsetHeight);
    const ro = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(() => setLift(el.offsetHeight));
    ro?.observe(el);
    return () => {
      ro?.disconnect();
      setLift(0);
    };
  }, []);

  // the field grows with what is typed, up to a few lines
  useLayoutEffect(() => {
    const el = field.current;
    if (!el) return;
    el.style.height = "auto";
    el.style.height = `${Math.min(el.scrollHeight, 120)}px`;
  }, [text, field]);

  const send = (ask: { preset: HandOffPreset } | { text: string }) => {
    if (sending) return;
    queueHandOff(item, target, ask);
  };
  const sendTyped = () => {
    const words = text.trim();
    if (!words || sending) return;
    setTypedAsk(key, "");
    send({ text: words });
  };
  useLayoutEffect(() => {
    if (!control) return;
    control.current = { ask: (preset) => send({ preset }) };
    return () => {
      control.current = null;
    };
  });
  const choose = (to: HandOffTarget) => setPicked({ target: to, lastTime: false, gone: false });
  const newAgent = () => {
    const ask = text.trim() || presets[0]?.ask || "";
    handOffToNewAgent(item, ask, (agent) => {
      setTypedAsk(key, "");
      choose(agent);
    }).catch((e) => toast(errorText(e), "error"));
  };

  const menuItems = (): MenuItem[] => {
    const { first, more } = agentChoices(page?.handoff, ownAgents());
    const on = (to: HandOffTarget) => (target.kind === "agent" && to.kind === "agent" ? agentPath(target) === agentPath(to) : target.kind === to.kind);
    const last = (to: HandOffTarget) => (at.lastTime && on(to) ? t("inbox-inboxdialogs.last_time") : undefined);
    const row = (to: HandOffTarget, key: string, label: string, icon: IconName, detail?: string): MenuItem =>
      ({ key, label, detail, icon, radio: true, checked: on(to), tag: last(to), onSelect: () => choose(to) });
    const agentRow = (a: AgentChoice) => row({ kind: "agent", ...a }, `agent:${agentPath(a)}`, a.title || t("inbox-quick.agent"), "agent", a.machine);
    return [
      row({ kind: "main" }, "main", t("inbox-quick.target_main"), "spark"),
      row({ kind: "new" }, "new", t("inbox-quick.target_new"), "compose"),
      { key: "new-agent", label: t("inbox-inboxdialogs.target_new_agent"), icon: "plus", divider: true, onSelect: newAgent },
      ...first.map(agentRow),
      ...(more.length ? [{ key: "more", label: t("inbox-quick.more_agents"), icon: "more" as const, children: more.map(agentRow), onSelect: () => {} }] : []),
    ];
  };

  if (!handOff && !draft) return null;
  return (
    <div ref={box} data-handoff-bar className="shrink-0 border-t border-line px-4 pt-3 pb-4 sm:px-6">
      <div className="mx-auto max-w-[760px]">
        <div className="flex items-center gap-1.5 overflow-x-auto scrollbar-none">
          {handOff && presets.map((p) => (
            <button key={p.id} type="button" disabled={sending} data-handoff-chip={p.id} onClick={() => send({ preset: p })}
              title={PRESET_KEYS[p.id] ? withKey(p.ask, PRESET_KEYS[p.id]) : p.ask}
              className="inline-flex h-7 shrink-0 items-center gap-1.5 rounded-full bg-surface px-3 text-tree-row font-medium whitespace-nowrap text-ink shadow-btn transition-colors duration-150 enabled:hover:bg-hover disabled:opacity-45">
              <Icon name={PRESET_ICONS[p.id] ?? "spark"} size={12} stroke={2.1} />
              {p.title}
            </button>
          ))}
          {draft && (
            <button type="button" data-handoff-chip="draft" onClick={draft.open} title={withKey(draft.label, "R")}
              className="inline-flex h-7 shrink-0 items-center gap-1.5 rounded-full bg-accent-tint px-3 text-tree-row font-medium whitespace-nowrap text-accent-ink transition-colors duration-150 hover:brightness-105">
              <Icon name="pencil" size={12} stroke={2.1} />
              {draft.label}
            </button>
          )}
          {handOff && <span className="ml-auto shrink-0 pl-2 text-submeta whitespace-nowrap text-ink-3 max-sm:hidden">{t("inbox-quick.one_tap_hint")}</span>}
        </div>
        {handOff && at.gone && <p className="mt-2 text-label text-orange" data-testid="handoff-last-gone">{t("inbox-inboxdialogs.last_gone")}</p>}
        {handOff && (
          <div className="mt-2.5 flex items-end gap-2">
            <button type="button" onClick={menu.open} aria-haspopup="menu" aria-expanded={Boolean(menu.anchor)} data-handoff-target
              aria-label={t("inbox-quick.target_label", { target: targetName(target) })}
              className="inline-flex h-9 max-w-[40%] shrink-0 items-center gap-1.5 rounded-control bg-field px-2.5 text-meta whitespace-nowrap text-ink transition-colors duration-150 hover:bg-hover-2">
              <Icon name={target.kind === "main" ? "spark" : target.kind === "new" ? "compose" : "agent"} size={13} className="shrink-0 text-ink-2" />
              <span className="min-w-0 truncate">{t("inbox-quick.hand_to", { target: targetName(target) })}</span>
              {at.lastTime && <span className="shrink-0 rounded-full bg-accent px-1.5 text-submeta leading-5 font-medium text-white">{t("inbox-inboxdialogs.last_time")}</span>}
              <Icon name="chevron" size={11} className="shrink-0 text-ink-3" />
            </button>
            <div className="flex min-h-9 min-w-0 flex-1 items-end rounded-control bg-surface shadow-inset-field focus-within:shadow-[inset_0_0_0_1px_var(--accent)]">
              <textarea ref={field} rows={1} value={text} data-handoff-field
                onChange={(e) => setTypedAsk(key, e.target.value)}
                onKeyDown={(e) => {
                  if (e.nativeEvent.isComposing || e.keyCode === 229) return;
                  if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
                    e.preventDefault();
                    sendTyped();
                  } else if (e.key === "Escape" && !e.defaultPrevented) {
                    // the single keys again
                    e.preventDefault();
                    e.currentTarget.blur();
                  }
                }}
                placeholder={t("inbox-quick.field_placeholder")}
                aria-label={t("inbox-quick.field_label")}
                className="block max-h-[120px] min-w-0 flex-1 resize-none bg-transparent py-2 pl-3 text-meta leading-5 text-ink outline-none placeholder:text-ink-3" />
              {text.trim() ? (
                <button type="button" onClick={sendTyped} disabled={sending} aria-label={t("inbox-inboxdialogs.send")} title={keys ? withKey(t("inbox-inboxdialogs.send"), keys) : t("inbox-inboxdialogs.send")}
                  className="m-1 flex size-7 shrink-0 items-center justify-center rounded-full bg-accent-ink text-surface transition-[filter] duration-150 enabled:hover:brightness-105 disabled:opacity-45">
                  <Icon name="arrowUp" size={14} stroke={2.4} />
                </button>
              ) : keys ? (
                <span aria-hidden className="m-1 shrink-0 self-center rounded-[6px] bg-field px-1.5 text-submeta leading-5 text-ink-3">{keys}</span>
              ) : null}
            </div>
          </div>
        )}
      </div>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} side="top" width={256} items={menuItems()} />}
    </div>
  );
}

/** What a hand-off's toast says. */
function toastText(job: HandOffJob<InboxItem>): string {
  const to = targetName(job.target);
  const what = job.label.length > 40 ? `${job.label.slice(0, 40)}…` : job.label;
  switch (job.phase) {
    case "queued":
      return t("inbox-quick.handing", { target: to, what });
    case "sending":
      return t("inbox-quick.sending", { target: to });
    case "sent":
      return t("inbox-quick.handed", { target: to });
    default:
      return t("inbox-quick.failed", { target: to, error: job.error || t("inbox-quick.not_sent") });
  }
}

/** A word on a toast that does something. */
function ToastButton({ children, onClick }: { children: React.ReactNode; onClick: () => void }) {
  return (
    <button type="button" onClick={onClick} className="touch-hit ml-1 shrink-0 font-semibold whitespace-nowrap text-accent hover:underline">
      {children}
    </button>
  );
}

/** The hand-offs' toasts, over the bottom of the pane they are in: above the item's bar when one is drawn. */
export function HandOffToasts({ className }: { className?: string }) {
  const jobs = useSyncExternalStore(handOffs.subscribe, handOffs.snapshot, handOffs.snapshot);
  const above = useLift();
  if (!jobs.length) return null;
  return (
    <div aria-live="polite" className={cx("pointer-events-none absolute inset-x-0 flex flex-col items-center gap-2 px-4", className)} style={{ bottom: above + 12 }}>
      {jobs.map((job) => (
        <div key={job.id} data-handoff-toast={job.phase}
          onPointerEnter={(e) => e.pointerType === "mouse" && handOffs.hold(job.id, true)}
          onPointerLeave={(e) => e.pointerType === "mouse" && handOffs.hold(job.id, false)}
          onFocus={() => handOffs.hold(job.id, true)}
          onBlur={(e) => !e.currentTarget.contains(e.relatedTarget as Node | null) && handOffs.hold(job.id, false)}
          className="pointer-events-auto flex max-w-md items-center gap-2 rounded-[10px] border border-tooltip-border bg-tooltip-bg px-3 py-2 text-tree-row text-tooltip-fg shadow-overlay"
          style={{ animation: `slide-up 220ms ${EASE} both` }}>
          {job.phase === "failed" && <Icon name="warning" size={13} stroke={2.2} className="shrink-0 text-red" />}
          {job.phase === "sent" && <Icon name="check" size={13} stroke={2.6} className="shrink-0 text-green" />}
          <span className="min-w-0">{toastText(job)}</span>
          {job.phase === "queued" && <ToastButton onClick={() => handOffs.undo(job.id)}>{t("lib-inbox.undo")}</ToastButton>}
          {(job.phase === "queued" || job.phase === "sent") && <ToastButton onClick={() => handOffs.view(job.id)}>{t("inbox-quick.view")}</ToastButton>}
          {job.phase === "failed" && <ToastButton onClick={() => handOffs.retry(job.id)}>{t("inbox-quick.retry")}</ToastButton>}
          {(job.phase === "sent" || job.phase === "failed") && (
            <button type="button" aria-label={t("ui-atoms.close")} title={t("ui-atoms.close")} onClick={() => handOffs.dismiss(job.id)}
              className="touch-hit -mr-1.5 ml-0.5 flex size-5 shrink-0 items-center justify-center rounded-[5px] text-tooltip-muted transition-colors duration-150 hover:bg-tooltip-border hover:text-tooltip-fg">
              <Icon name="x" size={12} stroke={2.2} />
            </button>
          )}
        </div>
      ))}
    </div>
  );
}
