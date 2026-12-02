// Execution-pool-first anchored model picker panel shared by Main Chat, Assistant Chat, and Agent Sessions.
// Lists configured node execution pools as first-class entries and restricts model/effort switching strictly
// to the models declared in each pool, with a secondary collapsed toggle to the raw launcher panel.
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

const PANEL_WIDTH = 360;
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
  const [expandedPoolId, setExpandedPoolId] = useState<string>(() => activeMatch?.option.id ?? options[0]?.id ?? "");
  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [pos, setPos] = useState<{ left: number; top: number; maxHeight: number } | null>(null);

  useEffect(() => {
    if (activeMatch?.option.id) {
      setExpandedPoolId(activeMatch.option.id);
    }
  }, [activeMatch?.option.id]);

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
      const width = Math.min(PANEL_WIDTH, vw - EDGE * 2);
      const left = Math.max(EDGE, Math.min(r.right - width, vw - width - EDGE));
      const spaceAbove = r.top - GAP - EDGE;
      const spaceBelow = vh - r.bottom - GAP - EDGE;
      const openBelow = spaceAbove < 220 && spaceBelow > spaceAbove;
      const maxHeight = Math.max(200, Math.min(480, openBelow ? spaceBelow : spaceAbove));
      const top = openBelow ? r.bottom + GAP : Math.max(EDGE, r.top - GAP - maxHeight);
      setPos({ left, top, maxHeight });
    };
    update();
    window.addEventListener("resize", update);
    window.addEventListener("scroll", update, true);
    return () => {
      window.removeEventListener("resize", update);
      window.removeEventListener("scroll", update, true);
    };
  }, [anchor, sheet]);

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

  const handleEffortClick = async (choice: PoolModelChoice, isCurrentChoice: boolean, nextEffort: string) => {
    if (busyKey) return;
    const concrete = concreteModelForPoolChoice(choice, nextEffort);
    setBusyKey(`${choice.key}:effort:${nextEffort}`);
    try {
      if (isCurrentChoice && onApplyEffort) {
        await onApplyEffort(choice, concrete, nextEffort);
      } else {
        const ok = await onPickChoice(choice, concrete, nextEffort);
        if (ok) onClose();
      }
    } finally {
      setBusyKey(null);
    }
  };

  const style: CSSProperties = sheet
    ? {}
    : pos
      ? { position: "fixed", left: pos.left, top: pos.top, width: Math.min(PANEL_WIDTH, window.innerWidth - EDGE * 2), maxHeight: pos.maxHeight }
      : { position: "fixed", visibility: "hidden" };

  const content = (
    <div
      ref={panelRef}
      role="dialog"
      aria-label="能力池模型选择"
      data-testid="pool-model-panel"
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

      <div className="flex items-center justify-between border-b border-line px-3.5 py-2 text-[11.5px] text-ink-3">
        <span className="font-medium text-ink-2">能力池（仅切换池内可选模型）</span>
        <span>{options.length} 个池子</span>
      </div>

      <div className="min-h-0 flex-1 space-y-1.5 overflow-y-auto p-2">
        {options.map((opt) => {
          const isActivePool = activeMatch?.option.id === opt.id;
          const isExpanded = expandedPoolId === opt.id;
          const primary = opt.models[0];
          const isCrossEngine = Boolean(currentEngine && opt.engine && opt.engine !== currentEngine);
          return (
            <div
              key={opt.id}
              data-testid={`pool-option-${opt.id}`}
              data-active-pool={isActivePool ? "true" : "false"}
              className={cx(
                "rounded-control border transition-colors",
                isActivePool
                  ? "border-ink/40 bg-field/70"
                  : "border-hairline bg-surface hover:border-line-strong",
                !opt.available && "opacity-60",
              )}
            >
              <div className="flex items-center gap-2 px-2.5 py-2">
                <button
                  type="button"
                  disabled={!opt.available || Boolean(busyKey)}
                  onClick={() => {
                    if (!primary) return;
                    if (isActivePool || opt.models.length > 1) {
                      setExpandedPoolId(isExpanded ? "" : opt.id);
                    } else {
                      void handleSelectChoice(primary);
                    }
                  }}
                  className="flex min-w-0 flex-1 items-center gap-2 text-left"
                >
                  <span className="flex size-6 shrink-0 items-center justify-center rounded-control bg-field">
                    <ProviderMark engine={opt.engine} size={14} />
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="flex items-center gap-1.5">
                      <span className="truncate text-[12.5px] font-semibold text-ink">{opt.name}</span>
                      {isActivePool && (
                        <span className="rounded bg-ink px-1.5 py-0.5 text-[10px] font-medium text-canvas">
                          当前
                        </span>
                      )}
                      {!isActivePool && isCrossEngine && opt.available && (
                        <span className="rounded bg-amber-500/15 px-1.5 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                          切换引擎
                        </span>
                      )}
                    </div>
                    <div className="truncate font-mono text-[11px] text-ink-3">
                      {primary ? primary.baseModel : "未指定模型"}
                      {opt.models.length > 1 ? ` · 共 ${opt.models.length} 个模型` : ""}
                      {opt.readyCount > 0 ? ` · ${opt.readyCount} 台就绪` : ""}
                    </div>
                  </div>
                </button>
                {opt.available && (
                  <button
                    type="button"
                    aria-label={isExpanded ? `收起 ${opt.name}` : `展开 ${opt.name}`}
                    data-testid={`pool-option-expand-${opt.id}`}
                    onClick={() => setExpandedPoolId(isExpanded ? "" : opt.id)}
                    className="flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 hover:bg-hover hover:text-ink"
                  >
                    <Icon name="chevronRight" size={12} className={cx("transition-transform", isExpanded && "rotate-90")} />
                  </button>
                )}
              </div>

              {!opt.available && opt.unavailable && (
                <div className="border-t border-hairline px-2.5 py-1.5 text-[11px] text-ink-3">
                  {opt.unavailable}
                </div>
              )}

              {isExpanded && opt.available && (
                <div className="space-y-2 border-t border-hairline px-2.5 py-2">
                  <div className="space-y-1">
                    {opt.models.map((choice) => {
                      const isCurrentChoice =
                        isActivePool && activeMatch?.choice.key === choice.key;
                      const choiceEffort = isCurrentChoice
                        ? (currentEffort || choice.effort)
                        : choice.effort;
                      return (
                        <div key={choice.key} className="space-y-1.5">
                          <button
                            type="button"
                            disabled={Boolean(choice.unavailable) || Boolean(busyKey)}
                            data-testid={`pool-model-${opt.id}-${choice.baseModel}`}
                            onClick={() => void handleSelectChoice(choice)}
                            className={cx(
                              "flex w-full items-center justify-between gap-2 rounded-control border px-2 py-1.5 text-left transition-colors",
                              isCurrentChoice
                                ? "border-ink bg-ink text-canvas"
                                : "border-hairline bg-surface text-ink hover:bg-hover",
                            )}
                          >
                            <div className="min-w-0 flex-1">
                              <div className="flex items-center gap-1.5">
                                <span className="truncate font-mono text-[11.5px] font-medium">
                                  {choice.baseModel}
                                </span>
                                <span className={cx("text-[10px]", isCurrentChoice ? "opacity-80" : "text-ink-3")}>
                                  {choice.primary ? "主选" : "备选"}
                                </span>
                              </div>
                              {choice.label && choice.label !== choice.baseModel && (
                                <div className={cx("truncate text-[10.5px]", isCurrentChoice ? "opacity-75" : "text-ink-3")}>
                                  {choice.label}
                                </div>
                              )}
                            </div>
                            {isCurrentChoice && <Icon name="check" size={12} />}
                          </button>

                          {choice.efforts.length > 0 && (isCurrentChoice || opt.models.length === 1) && (
                            <div className="flex flex-wrap items-center justify-between gap-1.5 pl-0.5">
                              <span className="text-[11px] text-ink-3">思考强度</span>
                              <div className="inline-flex flex-wrap rounded-control bg-field p-0.5">
                                {["", ...choice.efforts].map((lvl) => {
                                  const activeLvl =
                                    lvl === ""
                                      ? !choiceEffort
                                      : choiceEffort === lvl;
                                  return (
                                    <button
                                      key={lvl || "auto"}
                                      type="button"
                                      disabled={Boolean(busyKey)}
                                      data-testid={`pool-effort-${opt.id}-${lvl || "auto"}`}
                                      onClick={() => void handleEffortClick(choice, isCurrentChoice, lvl)}
                                      className={cx(
                                        "rounded-control px-2 py-0.5 text-[11px] font-medium transition-colors",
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
                        </div>
                      );
                    })}
                  </div>

                  {isActivePool && currentExtra && (
                    <div className="border-t border-hairline pt-2">{currentExtra}</div>
                  )}
                </div>
              )}
            </div>
          );
        })}
      </div>

      <div className="flex items-center justify-between gap-2 border-t border-line bg-inset/50 px-3 py-2 text-[11.5px]">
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
            className="text-ink-3 hover:text-ink"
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
