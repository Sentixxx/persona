// Sidebar bottom single-row circular quota strip (#2432, #19348, #19559, docs/server/usage-windows.md).
// Clicking toggles the native right-hand SidePanel (`{ kind: "usage" }`), keeping chat unobstructed on desktop.
import { Fragment, useState, type ReactNode } from "react";
import { t as tr } from "../i18n";
import { togglePanel, usePanel } from "../lib/panel";
import { useSidebarUsageMode, useUsageAlertAt } from "../lib/sidebar-usage";
import { isBalanceAccount, isHistoricalCodexReading, liveAccounts, protectReserve, remainingPercent, remainingTone, selectSidebarUsageItems, sidebarUsageNeedsAttention, sidebarWindowTitle, sourceNames, tightestRemaining, usedPercent, usePinnedUsageAccounts, useUsagePercentScale, useUsageWindows, type RemainingTone, type UnconnectedProvider, type UsageAccount } from "../lib/usage-windows";
import { cx } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { UsageUnconnectedLoader } from "./UsageUnconnectedLoader";

const clamp = (p: number) => Math.min(100, Math.max(0, p));
const shown = (p: number) => `${Math.round(p)}%`;
const RING_MASK = "radial-gradient(farthest-side, transparent calc(100% - 2.4px), #000 calc(100% - 2px))";
export const TONE_BG: Record<RemainingTone, string> = { green: "bg-green", orange: "bg-orange", red: "bg-red" };
export const TONE_TEXT: Record<RemainingTone, string> = { green: "text-green", orange: "text-orange", red: "text-red" };
const ITEM_NAME = "min-w-0 flex-1 truncate text-submeta text-ink-2";
const ITEM_VALUE = "shrink-0 text-submeta tabular-nums";

/** Inline circular ring for the single-row sidebar strip (#19559); popover/panel meters stay in the lazy chunk. */
function StripRing({ value, tone, stale, label }: { value?: number; tone?: RemainingTone; stale?: boolean; label?: string }) {
  if (value === undefined || !tone) {
    return <span className="inline-block h-4 w-4 shrink-0 rounded-full border border-dashed border-ink-3" aria-hidden="true" />;
  }
  const r = clamp(value);
  const track = r === 0 && tone === "red" && !stale ? "color-mix(in srgb, var(--red) 35%, transparent)" : "var(--line-strong)";
  return (
    <span
      role="progressbar"
      aria-label={label}
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={Math.round(r)}
      data-usage-ring
      data-tone={tone}
      className={cx("inline-block h-4 w-4 shrink-0 rounded-full", stale ? "text-ink-3" : TONE_TEXT[tone])}
      style={{ background: `conic-gradient(currentColor ${r}%, ${track} 0)`, WebkitMaskImage: RING_MASK, maskImage: RING_MASK }}
    />
  );
}

const EMPTY_UNCONNECTED: readonly UnconnectedProvider[] = [];

/** Single-row bottom usage strip (#19559); unconnected items render only when no live, notice, or historical rows exist. */
export function UsageBars({ accounts, unconnected = EMPTY_UNCONNECTED, now = Date.now(), attentionOnly = false }: { accounts: UsageAccount[]; unconnected?: readonly UnconnectedProvider[]; now?: number; attentionOnly?: boolean }) {
  const open = usePanel()?.kind === "usage";
  const pinnedIds = usePinnedUsageAccounts();
  const showUsed = useUsagePercentScale() === "used";
  const live = liveAccounts(accounts, now);
  const { items } = selectSidebarUsageItems(live, pinnedIds, attentionOnly);
  const notices = live.filter((a) => !isBalanceAccount(a) && a.windows.length === 0 && Boolean(a.notice?.trim() || a.headline?.trim())).slice(0, 2);

  const showHistorical = !items.length && live.some(isHistoricalCodexReading);
  const showUnconnected = !items.length && !notices.length && !showHistorical && unconnected.length > 0;
  if (!items.length && !notices.length && !showUnconnected && !showHistorical) return null;

  const unconnectedTip = showUnconnected ? tr("usage.sidebar_unconnected_tip", { names: unconnected.map((provider) => provider.title).join(", ") }) : undefined;
  const dense = items.length + notices.length >= 3;
  const entries: [string, ReactNode][] = items.map((item) => {
    if (item.kind === "balance") {
      const a = item.account;
      const amount = a.balance ? `${a.balance.currency} ${a.balance.amount}`.trim() : "—";
      return [
        item.key,
        <span className={cx("flex min-w-0 items-center gap-1", dense ? "shrink-0" : "flex-1", a.stale && "opacity-60")} title={`${a.name} · ${amount}`}>
          <span className={dense ? "sr-only" : ITEM_NAME}>{a.name}</span>
          <span className={cx(ITEM_VALUE, !a.balance || Number(a.balance.amount) === 0 ? "text-orange" : "text-ink-2")}>{amount}</span>
        </span>,
      ];
    }
    const a = item.account;
    const w = item.kind === "window" ? item.window : undefined;
    const { remaining, reserve } = w ? { remaining: remainingPercent(w.used_percent), reserve: protectReserve(w.protect_percent) ?? 0 } : tightestRemaining(a);
    const tone = remainingTone(remaining, reserve);
    const name = w ? sidebarWindowTitle(a, w) : a.name;
    const fullName = w ? `${name} ${w.label}` : a.name;
    const from = sourceNames(a);
    const value = showUsed ? usedPercent(w?.used_percent ?? 100 - remaining) : remaining;
    const percent = shown(value);
    const metric = showUsed ? tr("usage.used_short", { percent }) : tr("usage.left_short", { percent });
    const label = showUsed ? tr("usage.used_label", { name: fullName, percent }) : tr("usage.remaining_label", { name: fullName, percent });
    const title = [fullName, metric, from.length ? tr("usage.sources_title", { sources: from.join(" · ") }) : "", a.stale ? tr("usage.stale_title") : ""].filter(Boolean).join(" · ");
    return [
      item.key,
      <span data-usage-item="quota" data-usage-window={w ? item.key : undefined} className={cx("flex min-w-0 flex-1 items-center gap-1", dense && "justify-center", a.stale && "opacity-60")} title={title}>
        <StripRing value={value} tone={tone} stale={a.stale} label={label} />
        <span className={dense ? "sr-only" : ITEM_NAME}>{name}</span>
        {w && <span className={dense ? "sr-only" : "shrink-0 whitespace-nowrap text-submeta text-ink-3"}>{w.label}</span>}
        <span className={cx(ITEM_VALUE, "font-medium", a.stale ? "text-ink-2" : TONE_TEXT[tone])}>{percent}</span>
      </span>,
    ];
  });

  for (const a of notices) {
    const text = a.notice?.trim() || a.headline?.trim() || "";
    entries.push([
      `n:${a.id}`,
      <span data-usage-notice-strip={a.id} className={cx("flex min-w-0 flex-1 items-center gap-1.5", a.stale && "opacity-60")} title={`${a.name} · ${text}`}>
        <span className="h-2 w-2 shrink-0 rounded-full bg-orange" aria-hidden="true" />
        <span className="min-w-0 truncate text-submeta text-ink-2">{a.name}</span>
        <span className="min-w-0 flex-1 truncate text-submeta text-ink-3">{text}</span>
      </span>,
    ]);
  }

  return (
    <div className="relative shrink-0 px-2.5 pb-2 pt-1" data-usage-bars>
      <button
        type="button"
        onClick={() => togglePanel({ kind: "usage" })}
        aria-expanded={open}
        // Only override the accessible name for the unconnected strip; a connected button keeps the name built
        // from its visible provider names, percentages and warnings (review finding 4).
        aria-label={unconnectedTip}
        title={unconnectedTip ?? tr("usage.title")}
        className={cx(
          "touch-hit flex w-full items-center gap-1.5 overflow-hidden rounded-control px-2 py-1.5 text-left shadow-hairline transition-colors hover:bg-hover",
          open ? "bg-hover/80 ring-1 ring-accent" : "bg-surface",
        )}
      >
        {entries.map(([key, node], i) => (
          <Fragment key={key}>
            {i > 0 && <span className="h-3 w-px shrink-0 bg-line" aria-hidden="true" />}
            {node}
          </Fragment>
        ))}
        {showHistorical && (
          <span className="flex min-w-0 flex-1 items-center gap-1.5">
            <StripRing />
            <span className={ITEM_NAME}>{tr("usage.codex_local_reading")}</span>
          </span>
        )}
        {showUnconnected && (
          <span className="flex min-w-0 flex-1 items-center gap-1.5 text-submeta">
            <StripRing />
            <span
              data-usage-unconnected={unconnected[0]?.id}
              className="min-w-0 flex-1 truncate text-left font-medium text-ink-2"
            >
              {tr("usage.sidebar_unconnected")}
            </span>
            <Icon name="chevronRight" size={12} stroke={2.2} className="shrink-0 text-ink-3" aria-hidden="true" />
          </span>
        )}
      </button>
    </div>
  );
}

/** The sidebar mounts. */
export function SidebarUsage() {
  // Off in Settings (lib/sidebar-usage.ts): nothing mounts, so the usage windows are not even read.
  const mode = useSidebarUsageMode();
  return mode === "off" ? null : <SidebarUsageShown always={mode === "always"} />;
}

/** `always`: the card shows the tightest accounts whenever there is a reading, not only once one needs attention. */
function SidebarUsageShown({ always }: { always: boolean }) {
  useUsageAlertAt(); // draws again when the alert level changes: it decides the tones and whether the card shows
  const accounts = useUsageWindows();
  const pinned = usePinnedUsageAccounts();
  const [unconnected, setUnconnected] = useState(EMPTY_UNCONNECTED);
  const hasLiveAccounts = liveAccounts(accounts).length > 0;
  const shown = (always && hasLiveAccounts) || sidebarUsageNeedsAttention(accounts, pinned) || (!hasLiveAccounts && unconnected.length > 0);
  return (
    <>
      <UsageUnconnectedLoader accounts={accounts} onChange={setUnconnected} />
      {shown && <UsageBars accounts={accounts} unconnected={unconnected} attentionOnly={!always} />}
    </>
  );
}
