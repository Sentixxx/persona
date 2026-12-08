// The pool slots board at the top of Pools Studio (docs/assistant/execution-pools.md "Pool slots"): every binding slot
// and component panel the registry holds (lib/pool-slots.ts), grouped, each group and each panel folded on its own.
// Folded, a group says how many of its slots name a pool and a panel how many references it keeps, so the page stays
// short however many parts register. The folding is kept per browser.
import { useCallback, useEffect, useMemo, useState, useSyncExternalStore, type ComponentType, type ReactNode } from "react";
import { moduleOn, useModuleStates } from "../../core/module-host";
import { t } from "../../i18n";
import {
  loadPoolSlotSources,
  poolBindingSlots,
  poolPanels,
  poolReferenceIndex,
  poolSlotGroups,
  poolSlotsVersion,
  subscribePoolSlots,
  type PoolBindingContext,
  type PoolBindingSlot,
  type PoolComponentPanel,
  type PoolPanelPool,
  type PoolPanelProps,
  type PoolSlotReference,
} from "../../lib/pool-slots";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export const POOL_SLOTS_FOLD_KEY = "persona.poolSlotsFolding";

type Folding = Record<string, boolean>;

function readFolding(): Folding {
  try {
    const raw = localStorage.getItem(POOL_SLOTS_FOLD_KEY);
    const parsed: unknown = raw ? JSON.parse(raw) : {};
    return parsed && typeof parsed === "object" ? (parsed as Folding) : {};
  } catch {
    return {};
  }
}

function writeFolding(f: Folding) {
  try {
    localStorage.setItem(POOL_SLOTS_FOLD_KEY, JSON.stringify(f));
  } catch {
    // private mode: folding lasts for the page
  }
}

const present = (owner?: string) => !owner || moduleOn(owner);

/** The registered slots and panels whose module is on, their groups, and who refers to each pool. */
export function usePoolSlots(ctx: PoolBindingContext) {
  const version = useSyncExternalStore(subscribePoolSlots, poolSlotsVersion, poolSlotsVersion);
  useEffect(() => {
    void loadPoolSlotSources();
  }, []);
  const modules = useModuleStates();
  const bindings = useMemo(
    () => poolBindingSlots().filter((s) => present(s.ownerModule)),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [version, modules],
  );
  const panels = useMemo(
    () => poolPanels().filter((p) => present(p.ownerModule)),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [version, modules],
  );
  const groups = useMemo(
    () => poolSlotGroups().filter((g) => bindings.some((s) => s.group === g.id) || panels.some((p) => p.group === g.id)),
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [version, bindings, panels],
  );
  const [panelRefs, setPanelRefs] = useState<Record<string, readonly PoolSlotReference[] | undefined>>({});
  const reloadRefs = useCallback(async () => {
    const pairs = await Promise.all(
      panels.map(async (p) => [p.id, p.references ? await p.references().catch(() => undefined) : undefined] as const),
    );
    setPanelRefs(Object.fromEntries(pairs));
  }, [panels]);
  useEffect(() => {
    void reloadRefs();
  }, [reloadRefs]);
  const references = useMemo(
    () => poolReferenceIndex(bindings, ctx, panelRefs, (s) => t(s.labelKey)),
    [bindings, ctx, panelRefs],
  );
  return { bindings, panels, groups, panelRefs, references, reloadRefs };
}

interface BoardProps {
  slots: ReturnType<typeof usePoolSlots>;
  ctx: PoolBindingContext;
  pools: readonly PoolPanelPool[];
  /** Draws one binding slot's picker (Studio's own control, which knows pools, providers and the main-chat switch). */
  renderBinding: (slot: PoolBindingSlot) => ReactNode;
  /** Drawn after the board's heading row, inside it (Studio's main-chat switch banner). */
  children?: ReactNode;
}

export function PoolSlotsBoard({ slots, ctx, pools, renderBinding, children }: BoardProps) {
  const [folding, setFolding] = useState<Folding>(readFolding);
  const isOpen = (key: string, byDefault: boolean) => folding[key] ?? byDefault;
  const toggle = (key: string, byDefault: boolean) =>
    setFolding((f) => {
      const next = { ...f, [key]: !(f[key] ?? byDefault) };
      writeFolding(next);
      return next;
    });

  const boardOpen = isOpen("board", true);
  // Only slots with their own pool count as set or unset; a slot that always follows another is shown, not counted.
  const settable = slots.bindings.filter((s) => s.write);
  const boundTotal = settable.filter((s) => s.read(ctx)).length;

  return (
    <div className="border-b border-hairline bg-surface/60 px-5 py-2" data-testid="pool-slots-board">
      <button
        type="button"
        aria-expanded={boardOpen}
        data-testid="pool-slots-board-toggle"
        onClick={() => toggle("board", true)}
        className="flex w-full items-center gap-2 rounded-control py-1 text-left text-[11.5px] font-medium text-ink-3 hover:text-ink"
      >
        <Icon name="chevronRight" size={11} className={cx("transition-transform motion-reduce:transition-none", boardOpen && "rotate-90")} />
        <span>{t("execution.pool_board_title")}</span>
        <span className="font-normal">
          {t("execution.pool_board_summary", { bound: boundTotal, slots: settable.length, panels: slots.panels.length })}
        </span>
      </button>
      {boardOpen && (
        <div className="mt-1 space-y-1">
          {slots.groups.map((g) => {
            const key = `group:${g.id}`;
            const open = isOpen(key, Boolean(g.defaultOpen));
            const groupSlots = slots.bindings.filter((s) => s.group === g.id);
            const groupPanels = slots.panels.filter((p) => p.group === g.id);
            const groupSettable = groupSlots.filter((s) => s.write);
            const bound = groupSettable.filter((s) => s.read(ctx)).length;
            const refs = groupPanels.reduce((n, p) => n + (slots.panelRefs[p.id]?.length ?? 0), 0);
            return (
              <section key={g.id} data-pool-slot-group={g.id} className="rounded-control">
                <button
                  type="button"
                  aria-expanded={open}
                  data-testid={`pool-slot-group-toggle-${g.id}`}
                  onClick={() => toggle(key, Boolean(g.defaultOpen))}
                  className="flex w-full items-center gap-2 rounded-control px-1 py-1 text-left text-[12px] text-ink-2 hover:bg-hover"
                >
                  <Icon name="chevronRight" size={11} className={cx("shrink-0 transition-transform motion-reduce:transition-none", open && "rotate-90")} />
                  <span className="font-medium text-ink">{t(g.labelKey)}</span>
                  <span className="truncate text-[11px] text-ink-3" data-testid={`pool-slot-group-summary-${g.id}`}>
                    {[
                      groupSettable.length ? t("execution.pool_group_bound", { bound, total: groupSettable.length }) : "",
                      groupPanels.length ? t("execution.pool_group_refs", { count: refs }) : "",
                    ].filter(Boolean).join(" · ")}
                  </span>
                </button>
                {open && (
                  <div className="space-y-2 pb-2 pl-5 pt-1">
                    {groupSlots.length > 0 && (
                      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">{groupSlots.map((s) => renderBinding(s))}</div>
                    )}
                    {groupPanels.map((p) => (
                      <PanelRow
                        key={p.id}
                        panel={p}
                        refs={slots.panelRefs[p.id]}
                        open={isOpen(`panel:${p.id}`, false)}
                        onToggle={() => toggle(`panel:${p.id}`, false)}
                        pools={pools}
                        onChanged={() => void slots.reloadRefs()}
                      />
                    ))}
                  </div>
                )}
              </section>
            );
          })}
        </div>
      )}
      {children}
    </div>
  );
}

function PanelRow({
  panel,
  refs,
  open,
  onToggle,
  pools,
  onChanged,
}: {
  panel: PoolComponentPanel;
  refs: readonly PoolSlotReference[] | undefined;
  open: boolean;
  onToggle: () => void;
  pools: readonly PoolPanelPool[];
  onChanged: () => void;
}) {
  const [Panel, setPanel] = useState<ComponentType<PoolPanelProps> | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    if (!open || Panel) return;
    let live = true;
    panel
      .load()
      .then((c) => live && setPanel(() => c))
      .catch(() => live && setFailed(true));
    return () => {
      live = false;
    };
  }, [open, Panel, panel]);

  const distinct = refs ? new Set(refs.map((r) => r.poolId)).size : 0;
  return (
    <div className="rounded-control border border-hairline/70 bg-surface" data-pool-panel={panel.id}>
      <button
        type="button"
        aria-expanded={open}
        data-testid={`pool-panel-toggle-${panel.id}`}
        onClick={onToggle}
        className="flex w-full items-center gap-2 px-2.5 py-1.5 text-left text-[12px] hover:bg-hover"
      >
        <Icon name="chevronRight" size={11} className={cx("shrink-0 text-ink-3 transition-transform motion-reduce:transition-none", open && "rotate-90")} />
        <span className="shrink-0 font-medium text-ink">{t(panel.titleKey)}</span>
        <span className="min-w-0 truncate text-[11px] text-ink-3">{t(panel.hintKey)}</span>
        {refs && (
          <span className="ml-auto shrink-0 text-[11px] text-ink-3" data-testid={`pool-panel-summary-${panel.id}`}>
            {t("execution.pool_panel_summary", { count: refs.length, pools: distinct })}
          </span>
        )}
      </button>
      {open && (
        <div className="border-t border-hairline/70 px-2.5 py-2">
          {Panel ? (
            <Panel pools={pools} onChanged={onChanged} />
          ) : failed ? (
            <p className="text-[12px] text-red">{t("execution.pool_panel_failed")}</p>
          ) : (
            <p className="text-[12px] text-ink-3">{t("execution.pool_panel_loading")}</p>
          )}
        </div>
      )}
    </div>
  );
}

/** The "used by" mark on a pool card: how many slots name the pool, their names in the tooltip. */
export function PoolUsageBadge({ users }: { users: readonly string[] | undefined }) {
  if (!users?.length) return null;
  return (
    <span
      data-testid="pool-usage-badge"
      title={t("execution.pool_used_by", { names: users.join(", ") })}
      className="shrink-0 whitespace-nowrap rounded-full bg-accent-tint px-1.5 py-0.5 text-[10px] font-medium text-accent-ink"
    >
      {t("execution.pool_used_by_count", { count: users.length })}
    </span>
  );
}
