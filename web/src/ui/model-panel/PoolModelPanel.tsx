// Execution-pool-first anchored model picker panel shared by Main Chat, Assistant Chat, and Agent Sessions.
// Adaptive layout:
// - Two-column (Option 1) on desktop when multiple pools exist and at least one pool has >1 model.
// - Clean single-column when every pool has <=1 model or only 1 pool exists (no wasted split pane).
// Thinking effort is strictly isolated in its own dedicated bottom control bar for the currently active model,
// separate from pool/model selection.
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type CSSProperties, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { afterBack, useCloseOnBack } from "../../lib/back-close";
import {
  concreteModelForPoolChoice,
  matchActivePoolChoice,
  POOL_EFFORT_LABELS,
  type PoolModelChoice,
  type ResolvedPoolOption,
} from "../../lib/pool-picker";
import { navigate } from "../../lib/router";
import { cx } from "../atoms";
import { Icon } from "../icons";
import { returnFocus, SHEET_QUERY, useMedia } from "../overlay";
import { ProviderMark } from "./ProviderMark";

const SINGLE_COL_WIDTH = 348;
const TWO_COL_WIDTH = 468;
const GAP = 6;
const EDGE = 8;

export interface PoolModelPanelProps {
  anchor: HTMLElement;
  onClose: () => void;
  options: readonly ResolvedPoolOption[];
  current: {
    launcher?: string;
    model?: string;
    effort?: string;
    engine?: string;
  };
  /** Called when the user picks a pool candidate model (with resolved concrete model ID and effort). */
  onPickChoice: (choice: PoolModelChoice, concreteModel: string, effort: string) => Promise<boolean>;
  /** Called when the user changes thinking effort on the currently active pool model. */
  onApplyEffort?: (choice: PoolModelChoice, concreteModel: string, effort: string) => Promise<boolean>;
  /** Switches to the legacy raw launcher ModelPanel for this opening. */
  onOpenAdvanced?: () => void;
  /** Optional custom handler for "Manage pools"; defaults to navigating to /pools. */
  onManagePools?: () => void;
  header?: ReactNode;
  banner?: ReactNode;
  currentExtra?: ReactNode;
  /** True while a confirmation dialog (e.g. cross-engine switch) sits above the panel. */
  held?: boolean;
}

function modelPrimaryLabel(choice: PoolModelChoice): string {
  return choice.label?.trim() || choice.baseModel || "默认模型";
}

function modelSecondaryId(choice: PoolModelChoice): string | null {
  const primary = modelPrimaryLabel(choice);
  if (!choice.baseModel || choice.baseModel === primary) return null;
  return choice.baseModel;
}

export function PoolModelPanel({
  anchor,
  onClose,
  options,
  current,
  onPickChoice,
  onApplyEffort,
  onOpenAdvanced,
  onManagePools,
  header,
  banner,
  currentExtra,
  held = false,
}: PoolModelPanelProps): ReactNode {
  const sheet = useMedia(SHEET_QUERY);
  const panelRef = useRef<HTMLDivElement>(null);
  const heldRef = useRef(held);
  heldRef.current = held;

  const activeMatch = useMemo(() => matchActivePoolChoice(options, current), [options, current]);
  const [selectedPoolId, setSelectedPoolId] = useState<string>(() => activeMatch?.option.id ?? options[0]?.id ?? "");
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [pos, setPos] = useState<{ left: number; top?: number; bottom?: number; maxHeight: number } | null>(null);

  const multiPool = options.length > 1;
  const hasMultiModelPool = useMemo(() => options.some((o) => o.models.length > 1), [options]);
  const twoColumn = !sheet && multiPool && hasMultiModelPool;
  const panelWidth = twoColumn ? TWO_COL_WIDTH : SINGLE_COL_WIDTH;

  useEffect(() => {
    if (activeMatch?.option.id) {
      setSelectedPoolId(activeMatch.option.id);
    }
  }, [activeMatch?.option.id]);

  const inspectedPool = useMemo(
    () => options.find((o) => o.id === selectedPoolId) ?? activeMatch?.option ?? options[0] ?? null,
    [options, selectedPoolId, activeMatch?.option],
  );

  useCloseOnBack(true, () => {
    if (!heldRef.current) onClose();
  });

  useLayoutEffect(() => {
    if (sheet) {
      setPos(null);
      return;
    }
    const update = () => {
      const r = anchor.getBoundingClientRect();
      const vw = window.innerWidth;
      const vh = window.innerHeight;
      const width = Math.min(panelWidth, vw - EDGE * 2);
      const left = Math.max(EDGE, Math.min(r.right - width, vw - width - EDGE));
      const spaceAbove = r.top - GAP - EDGE;
      const spaceBelow = vh - r.bottom - GAP - EDGE;
      const openBelow = spaceAbove < 220 && spaceBelow > spaceAbove;
      const maxHeight = Math.max(220, Math.min(480, openBelow ? spaceBelow : spaceAbove));
      if (openBelow) {
        setPos({ left, top: Math.max(EDGE, r.bottom + GAP), maxHeight });
      } else {
        setPos({ left, bottom: Math.max(EDGE, vh - r.top + GAP), maxHeight });
      }
    };
    update();
    window.addEventListener("resize", update);
    window.addEventListener("scroll", update, true);
    return () => {
      window.removeEventListener("resize", update);
      window.removeEventListener("scroll", update, true);
    };
  }, [anchor, sheet, panelWidth]);

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape" && !heldRef.current) {
        e.preventDefault();
        onClose();
        if (panelRef.current) returnFocus(panelRef.current, anchor);
      }
    };
    const onPointerDown = (e: MouseEvent) => {
      if (heldRef.current) return;
      const target = e.target as Node | null;
      if (!target) return;
      if (panelRef.current?.contains(target) || anchor.contains(target)) return;
      onClose();
    };
    document.addEventListener("keydown", onKey);
    document.addEventListener("mousedown", onPointerDown);
    return () => {
      document.removeEventListener("keydown", onKey);
      document.removeEventListener("mousedown", onPointerDown);
    };
  }, [anchor, onClose]);

  const currentEffort = (current.effort ?? "").trim().toLowerCase();
  const currentEngine = (current.engine ?? "").trim().toLowerCase();

  const handleSelectChoice = async (choice: PoolModelChoice, effortOverride?: string) => {
    if (busyKey) return;
    const eff = effortOverride !== undefined ? effortOverride : choice.effort || "";
    const concrete = concreteModelForPoolChoice(choice, eff);
    setBusyKey(choice.key);
    try {
      const ok = await onPickChoice(choice, concrete, eff);
      if (ok) onClose();
    } finally {
      setBusyKey(null);
    }
  };

  const handleActiveEffortClick = async (nextEffort: string) => {
    const targetChoice = activeMatch?.choice;
    if (!targetChoice || busyKey) return;
    const concrete = concreteModelForPoolChoice(targetChoice, nextEffort);
    setBusyKey(`${targetChoice.key}:effort:${nextEffort}`);
    try {
      if (onApplyEffort) {
        await onApplyEffort(targetChoice, concrete, nextEffort);
      } else {
        const ok = await onPickChoice(targetChoice, concrete, nextEffort);
        if (ok) onClose();
      }
    } finally {
      setBusyKey(null);
    }
  };

  const activeChoice = activeMatch?.choice ?? null;
  const activePoolId = activeMatch?.option.id ?? "";
  const activeEffortValue = currentEffort || activeChoice?.effort || "";
  const effortLevels = useMemo(() => {
    if (!activeChoice || activeChoice.efforts.length === 0) return [];
    // Concrete effort-suffixed models (e.g. Antigravity gemini-4-neon-low/medium/high/xhigh) have explicit levels only.
    if (activeChoice.variants) return activeChoice.efforts;
    return ["", ...activeChoice.efforts];
  }, [activeChoice]);

  const style: CSSProperties = sheet
    ? {}
    : pos
      ? {
          position: "fixed",
          left: pos.left,
          ...(pos.top !== undefined ? { top: pos.top } : {}),
          ...(pos.bottom !== undefined ? { bottom: pos.bottom } : {}),
          width: Math.min(panelWidth, window.innerWidth - EDGE * 2),
          maxHeight: pos.maxHeight,
        }
      : { position: "fixed", visibility: "hidden" };

  const renderModelRows = (pool: ResolvedPoolOption) => {
    const isActivePool = activePoolId === pool.id;
    const isCrossEngine = Boolean(currentEngine && pool.engine && pool.engine !== currentEngine);
    return (
      <div className="flex min-h-0 flex-1 flex-col">
        <div className="flex items-center justify-between px-3 pt-2.5 pb-1 text-[11px] text-ink-3">
          <span className="font-medium">池内模型</span>
          <span>{pool.models.length} 个可选</span>
        </div>

        {!pool.available && pool.unavailable && (
          <div className="mx-2.5 mb-1.5 rounded-control bg-field/70 px-2.5 py-1.5 text-[11.5px] text-ink-3">
            {pool.unavailable}
          </div>
        )}

        {pool.available && !isActivePool && isCrossEngine && (
          <div className="mx-2.5 mb-1.5 flex items-center gap-1.5 rounded-control bg-amber-500/10 px-2.5 py-1.5 text-[11px] text-amber-600 dark:text-amber-400">
            <span className="size-1.5 shrink-0 rounded-full bg-amber-500" />
            <span>切换到「{pool.name}」需确认切换引擎</span>
          </div>
        )}

        <div className="min-h-0 flex-1 space-y-0.5 overflow-y-auto px-1.5 pb-2">
          {pool.models.map((choice) => {
            const isCurrentChoice = isActivePool && activeChoice?.key === choice.key;
            const title = modelPrimaryLabel(choice);
            const subId = modelSecondaryId(choice);
            return (
              <button
                key={choice.key}
                type="button"
                disabled={!pool.available || Boolean(choice.unavailable) || Boolean(busyKey)}
                data-testid={`pool-model-${pool.id}-${choice.baseModel}`}
                onClick={() => void handleSelectChoice(choice)}
                className={cx(
                  "flex w-full items-center justify-between gap-2.5 rounded-control px-2.5 py-2 text-left transition-colors",
                  isCurrentChoice
                    ? "bg-field text-ink"
                    : "text-ink-2 hover:bg-hover hover:text-ink",
                  (!pool.available || choice.unavailable) && "cursor-not-allowed opacity-50",
                )}
              >
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-1.5">
                    <span className={cx("truncate text-[13px] leading-snug", isCurrentChoice ? "font-semibold text-ink" : "font-medium")}>
                      {title}
                    </span>
                    {choice.primary && pool.models.length > 1 && (
                      <span className="shrink-0 rounded bg-surface px-1.5 py-0.5 text-[10px] font-medium text-ink-3 shadow-hairline">
                        默认
                      </span>
                    )}
                  </div>
                  {subId && (
                    <div className="mt-0.5 truncate font-mono text-[11px] text-ink-3">
                      {subId}
                    </div>
                  )}
                </div>
                {isCurrentChoice && <Icon name="check" size={14} stroke={2.2} className="shrink-0 text-ink" />}
              </button>
            );
          })}
        </div>
      </div>
    );
  };

  const renderSingleColumnPools = () => (
    <div className="flex min-h-0 flex-1 flex-col">
      <div className="flex items-center justify-between px-3 pt-2.5 pb-1 text-[11px] text-ink-3">
        <span className="font-medium">能力池</span>
        <span>{options.length} 个可选</span>
      </div>
      <div className="min-h-0 flex-1 space-y-0.5 overflow-y-auto px-1.5 pb-2">
        {options.map((opt) => {
          const isActivePool = activePoolId === opt.id;
          const primary = opt.models[0];
          const isCrossEngine = Boolean(currentEngine && opt.engine && opt.engine !== currentEngine);
          const modelTitle = primary ? modelPrimaryLabel(primary) : "未指定模型";
          const modelSub = primary ? modelSecondaryId(primary) : null;
          return (
            <div
              key={opt.id}
              data-testid={`pool-option-${opt.id}`}
              data-active-pool={isActivePool ? "true" : "false"}
            >
              <button
                type="button"
                disabled={!opt.available || !primary || Boolean(busyKey)}
                data-testid={primary ? `pool-model-${opt.id}-${primary.baseModel}` : undefined}
                onClick={() => {
                  if (primary) void handleSelectChoice(primary);
                }}
                className={cx(
                  "relative flex w-full items-center gap-2.5 rounded-control px-2.5 py-2 text-left transition-colors",
                  isActivePool
                    ? "bg-field text-ink"
                    : "text-ink-2 hover:bg-hover hover:text-ink",
                  !opt.available && "cursor-not-allowed opacity-55",
                )}
              >
                {isActivePool && (
                  <span aria-hidden className="absolute top-2 bottom-2 left-0.5 w-[2.5px] rounded-full bg-ink" />
                )}
                <span className="flex size-6 shrink-0 items-center justify-center rounded-control bg-inset">
                  <ProviderMark engine={opt.engine} size={14} />
                </span>
                <div className="min-w-0 flex-1">
                  <div className="flex items-center gap-1.5">
                    <span className={cx("truncate text-[13px] leading-snug", isActivePool ? "font-semibold text-ink" : "font-medium")}>
                      {opt.name}
                    </span>
                    {opt.available && (
                      <span
                        aria-hidden
                        className={cx(
                          "size-1.5 shrink-0 rounded-full",
                          !isActivePool && isCrossEngine ? "bg-amber-500" : "bg-emerald-500",
                        )}
                      />
                    )}
                    {!isActivePool && isCrossEngine && opt.available && (
                      <span className="shrink-0 rounded bg-amber-500/12 px-1.5 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                        跨引擎
                      </span>
                    )}
                    {opt.readyCount > 0 && (
                      <span className="ml-auto shrink-0 rounded bg-inset px-1.5 py-0.5 text-[10px] text-ink-3">
                        {opt.readyCount}台
                      </span>
                    )}
                  </div>
                  <div className="mt-0.5 truncate text-[11.5px] text-ink-3">
                    <span>{modelTitle}</span>
                    {modelSub && <span className="ml-1.5 font-mono text-[10.5px] opacity-80">{modelSub}</span>}
                  </div>
                </div>
                <span className="flex w-4 shrink-0 items-center justify-center">
                  {isActivePool && <Icon name="check" size={14} stroke={2.2} className="text-ink" />}
                </span>
              </button>
              {!opt.available && opt.unavailable && (
                <div className="px-3 pb-1.5 text-[11px] text-ink-3">{opt.unavailable}</div>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );

  const content = (
    <div
      ref={panelRef}
      role="dialog"
      aria-label="能力池模型选择"
      data-testid="pool-model-panel"
      data-layout={twoColumn ? "two-column" : "single-column"}
      style={style}
      className={cx(
        "z-[120] flex flex-col overflow-hidden border border-line-strong bg-surface text-ink shadow-xl",
        sheet
          ? "fixed inset-x-0 bottom-0 max-h-[82dvh] rounded-t-2xl pb-[env(safe-area-inset-bottom)]"
          : "rounded-card",
      )}
    >
      {header}
      {banner}

      {/* Main pool & model selection area (isolated from thinking effort) */}
      {twoColumn ? (
        <div className="flex min-h-0 flex-1 overflow-hidden">
          <div className="flex w-[176px] shrink-0 flex-col border-r border-line bg-inset/25">
            <div className="px-3 pt-2.5 pb-1 text-[11px] font-medium text-ink-3">能力池</div>
            <div className="min-h-0 flex-1 space-y-0.5 overflow-y-auto px-1.5 pb-2">
              {options.map((opt) => {
                const isActivePool = activePoolId === opt.id;
                const isSelected = inspectedPool?.id === opt.id;
                const isCrossEngine = Boolean(currentEngine && opt.engine && opt.engine !== currentEngine);
                return (
                  <button
                    key={opt.id}
                    type="button"
                    data-testid={`pool-option-${opt.id}`}
                    data-active-pool={isActivePool ? "true" : "false"}
                    data-selected-pool={isSelected ? "true" : "false"}
                    onClick={() => setSelectedPoolId(opt.id)}
                    className={cx(
                      "relative flex w-full items-center gap-2 rounded-control px-2 py-2 text-left transition-colors",
                      isSelected
                        ? "bg-field text-ink"
                        : "text-ink-2 hover:bg-hover hover:text-ink",
                      !opt.available && "opacity-55",
                    )}
                  >
                    {isSelected && (
                      <span aria-hidden className="absolute top-2 bottom-2 left-0.5 w-[2.5px] rounded-full bg-ink" />
                    )}
                    <span className="flex size-5 shrink-0 items-center justify-center rounded bg-inset">
                      <ProviderMark engine={opt.engine} size={13} />
                    </span>
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-1">
                        <span className={cx("truncate text-[12.5px]", isSelected ? "font-semibold text-ink" : "font-medium")}>
                          {opt.name}
                        </span>
                        {opt.available && (
                          <span
                            aria-hidden
                            className={cx(
                              "size-1.5 shrink-0 rounded-full",
                              !isActivePool && isCrossEngine ? "bg-amber-500" : "bg-emerald-500",
                            )}
                          />
                        )}
                      </div>
                      <div className="mt-0.5 flex items-center gap-1 text-[10px] text-ink-3">
                        {opt.readyCount > 0 && <span>{opt.readyCount}台</span>}
                        {!isActivePool && isCrossEngine && opt.available && (
                          <span className="rounded bg-amber-500/12 px-1 text-amber-600 dark:text-amber-400">
                            跨引擎
                          </span>
                        )}
                      </div>
                    </div>
                  </button>
                );
              })}
            </div>
          </div>

          <div className="flex min-w-0 flex-1 flex-col">
            {inspectedPool ? renderModelRows(inspectedPool) : null}
          </div>
        </div>
      ) : !multiPool && inspectedPool ? (
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="flex items-center gap-2 border-b border-line px-3 py-2 text-[12px]">
            <ProviderMark engine={inspectedPool.engine} size={14} />
            <span className="font-semibold text-ink">{inspectedPool.name}</span>
            {inspectedPool.readyCount > 0 && (
              <span className="ml-auto rounded bg-inset px-1.5 py-0.5 text-[10px] text-ink-3">
                {inspectedPool.readyCount}台就绪
              </span>
            )}
          </div>
          {renderModelRows(inspectedPool)}
        </div>
      ) : hasMultiModelPool && sheet ? (
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="flex gap-1.5 overflow-x-auto border-b border-line px-3 py-2">
            {options.map((opt) => {
              const isSelected = inspectedPool?.id === opt.id;
              return (
                <button
                  key={opt.id}
                  type="button"
                  data-testid={`pool-option-${opt.id}`}
                  data-active-pool={activePoolId === opt.id ? "true" : "false"}
                  onClick={() => setSelectedPoolId(opt.id)}
                  className={cx(
                    "inline-flex shrink-0 items-center gap-1.5 rounded-full px-2.5 py-1 text-[12px] font-medium transition-colors",
                    isSelected ? "bg-field text-ink shadow-hairline" : "text-ink-3 hover:bg-hover hover:text-ink",
                  )}
                >
                  <ProviderMark engine={opt.engine} size={12} />
                  <span>{opt.name}</span>
                </button>
              );
            })}
          </div>
          {inspectedPool ? renderModelRows(inspectedPool) : null}
        </div>
      ) : (
        renderSingleColumnPools()
      )}

      {/* Isolated Thinking Effort section: strictly adjusts the currently running model */}
      {activeChoice && effortLevels.length > 0 && (
        <div
          data-testid="pool-effort-section"
          className="flex flex-wrap items-center justify-between gap-2 border-t border-line bg-inset/30 px-3.5 py-2.5"
        >
          <div className="min-w-0">
            <div className="text-[12px] font-medium text-ink-2">思考强度</div>
            <div className="truncate text-[10.5px] text-ink-3">
              当前 · {modelPrimaryLabel(activeChoice)}
            </div>
          </div>
          <div className="inline-flex flex-wrap items-center rounded-full border border-line bg-field/70 p-0.5">
            {effortLevels.map((lvl) => {
              const activeLvl = lvl === "" ? !activeEffortValue : activeEffortValue === lvl;
              return (
                <button
                  key={lvl || "auto"}
                  type="button"
                  disabled={Boolean(busyKey)}
                  data-testid={`pool-effort-${activePoolId}-${lvl || "auto"}`}
                  onClick={() => void handleActiveEffortClick(lvl)}
                  className={cx(
                    "rounded-full px-2.5 py-0.5 text-[11.5px] font-medium transition-colors",
                    activeLvl
                      ? "bg-surface text-ink shadow-xs"
                      : "text-ink-3 hover:text-ink",
                  )}
                >
                  {POOL_EFFORT_LABELS[lvl] ?? lvl}
                </button>
              );
            })}
          </div>
        </div>
      )}

      {currentExtra && (
        <div className="border-t border-line px-3.5 py-2">{currentExtra}</div>
      )}

      <div className="flex items-center justify-between gap-2 border-t border-line bg-inset/50 px-3.5 py-2 text-[11.5px]">
        <button
          type="button"
          data-testid="pool-panel-manage-link"
          onClick={() => {
            onClose();
            if (onManagePools) onManagePools();
            else afterBack(() => navigate("/pools"));
          }}
          className="font-medium text-accent-ink hover:underline"
        >
          管理能力池 →
        </button>
        {onOpenAdvanced && (
          <button
            type="button"
            data-testid="pool-panel-advanced-toggle"
            onClick={onOpenAdvanced}
            className="rounded-control border border-line bg-surface/60 px-2.5 py-1 text-[11px] text-ink-2 transition-colors hover:bg-hover hover:text-ink"
          >
            高级：底层连接
          </button>
        )}
      </div>
    </div>
  );

  return createPortal(
    sheet ? (
      <div className="fixed inset-0 z-[119] bg-black/35" onMouseDown={() => { if (!heldRef.current) onClose(); }}>
        <div onMouseDown={(e) => e.stopPropagation()}>{content}</div>
      </div>
    ) : content,
    document.body,
  );
}
