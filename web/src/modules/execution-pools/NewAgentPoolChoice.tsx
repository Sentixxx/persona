// New Agent's execution pool choice (docs/assistant/execution-pools.md, #19426):
// rendered inside New Agent's Advanced options slot when the execution-pools module is enabled and the hub has
// at least one node pool; Manual computer & model remains the default.
import { useEffect, useMemo, useState } from "react";
import type { NewAgentSlotProps } from "../../core/module-host";
import { currentLanguage, t } from "../../i18n";
import { executionPools, type ExecutionPoolView } from "../../lib/execution-pools";
import { buildPoolOptions, concreteModelForPoolChoice, POOL_EFFORT_LABELS } from "../../lib/pool-picker";
import { navigate } from "../../lib/router";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ProviderMark } from "../../ui/model-panel/ProviderMark";

export function NewAgentPoolChoice({ open, machineId, offer }: NewAgentSlotProps) {
  const [nodePools, setNodePools] = useState<ExecutionPoolView[]>([]);
  const [selectedPool, setSelectedPool] = useState("");
  const [selectedPoolModelKey, setSelectedPoolModelKey] = useState("");
  const [selectedPoolEffort, setSelectedPoolEffort] = useState("");

  useEffect(() => {
    if (!open) {
      setSelectedPool("");
      setSelectedPoolModelKey("");
      setSelectedPoolEffort("");
      return;
    }
    let live = true;
    executionPools()
      .then((v) => {
        if (!live) return;
        setNodePools((v?.pools ?? []).filter((p) => (p.kind || "node") === "node"));
      })
      .catch(() => {
        if (live) setNodePools([]);
      });
    return () => {
      live = false;
    };
  }, [open]);

  const poolOptions = useMemo(() => buildPoolOptions(nodePools), [nodePools]);
  const activePoolOption = useMemo(
    () => (selectedPool ? poolOptions.find((o) => o.id === selectedPool) ?? null : null),
    [selectedPool, poolOptions],
  );
  const activePoolChoice = useMemo(() => {
    if (!activePoolOption) return null;
    return activePoolOption.models.find((m) => m.key === selectedPoolModelKey) ?? activePoolOption.models[0] ?? null;
  }, [activePoolOption, selectedPoolModelKey]);

  useEffect(() => {
    if (!open || !selectedPool) {
      offer(undefined);
      return;
    }
    const eff = selectedPoolEffort || activePoolChoice?.effort || "";
    const poolModel = activePoolChoice ? concreteModelForPoolChoice(activePoolChoice, eff) : undefined;
    offer({
      pool: selectedPool,
      stickyMachine: machineId || undefined,
      launcher: "",
      ...(poolModel ? { model: poolModel } : {}),
      ...(eff ? { effort: eff } : {}),
      ...(activePoolOption
        ? {
            displayLauncher: activePoolOption.name,
            displayEngine: activePoolOption.engine,
            displayModel: activePoolChoice?.baseModel || poolModel,
          }
        : {}),
    });
  }, [open, selectedPool, machineId, activePoolOption, activePoolChoice, selectedPoolEffort, offer]);

  const zh = currentLanguage() !== "en";

  return (
    <div>
      <div className="mb-1.5 flex items-center justify-between gap-2">
        <span className="text-[12px] font-medium text-ink-2">{t("execution.pool_new_agent_label")}</span>
        <button
          type="button"
          data-testid="new-agent-manage-pools"
          onClick={() => navigate("/pools")}
          className="inline-flex items-center gap-1 text-[11.5px] font-medium text-accent-ink hover:underline"
        >
          <Icon name="gear" size={11} />
          {zh ? "管理能力池" : "Manage pools" /* i18n-ignore */}
        </button>
      </div>
      <select
        aria-label={t("execution.pool_new_agent_label")}
        data-testid="new-agent-execution-pool"
        value={selectedPool}
        onChange={(e) => {
          const nextId = e.target.value;
          setSelectedPool(nextId);
          const nextOpt = poolOptions.find((o) => o.id === nextId);
          const first = nextOpt?.models[0];
          setSelectedPoolModelKey(first?.key ?? "");
          setSelectedPoolEffort(first?.effort ?? "");
        }}
        className="h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)]"
      >
        <option value="">
          {zh ? "默认能力池（跟随默认 Agent）" : "Default pool (follow Default Agent)" /* i18n-ignore */}
        </option>
        {nodePools.map((p) => (
          <option key={p.id} value={p.id}>
            {p.name || p.id} ({p.ready_machines.length > 0 ? t("execution.pool_short_ready", { count: p.ready_machines.length }) : t("execution.pool_short_auto")})
          </option>
        ))}
      </select>
      {activePoolOption && activePoolOption.models.length > 0 && (
        <div className="mt-2 space-y-2 rounded-control border border-hairline bg-surface/60 p-2.5" data-testid="new-agent-pool-models">
          <div className="flex flex-wrap gap-1.5">
            {activePoolOption.models.map((choice) => {
              const picked = activePoolChoice?.key === choice.key;
              return (
                <button
                  key={choice.key}
                  type="button"
                  onClick={() => {
                    setSelectedPoolModelKey(choice.key);
                    setSelectedPoolEffort(choice.effort);
                  }}
                  className={cx(
                    "inline-flex items-center gap-1.5 rounded-control border px-2.5 py-1 font-mono text-[11.5px] transition-colors",
                    picked
                      ? "border-ink bg-ink text-canvas"
                      : "border-hairline bg-field/60 text-ink-2 hover:text-ink",
                  )}
                >
                  <ProviderMark engine={choice.engine} size={12} />
                  <span>{choice.baseModel}</span>
                  <span className={cx("font-sans text-[10px]", picked ? "opacity-80" : "text-ink-3")}>
                    {choice.primary
                      ? (zh ? "主选" : "Primary") // i18n-ignore
                      : (zh ? "备选" : "Fallback") // i18n-ignore
                    }
                  </span>
                </button>
              );
            })}
          </div>
          {activePoolChoice && activePoolChoice.efforts.length > 0 && (
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-[11px] text-ink-3">{t("execution.effort")}</span>
              <div className="inline-flex flex-wrap rounded-control bg-field p-0.5">
                {["", ...activePoolChoice.efforts].map((lvl) => {
                  const effNow = selectedPoolEffort || activePoolChoice.effort || "";
                  const activeLvl = lvl === "" ? !effNow : effNow === lvl;
                  return (
                    <button
                      key={lvl || "auto"}
                      type="button"
                      onClick={() => setSelectedPoolEffort(lvl)}
                      className={cx(
                        "rounded-control px-2 py-0.5 text-[11px] font-medium transition-colors",
                        activeLvl ? "bg-surface text-ink shadow-xs" : "text-ink-3 hover:text-ink",
                      )}
                    >
                      {lvl === "" ? t("execution.automatic") : (POOL_EFFORT_LABELS[lvl] ?? lvl)}
                    </button>
                  );
                })}
              </div>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
