// Unified Execution Pool + Model + Effort picker (docs/assistant/execution-pools.md):
// rendered inside New Agent and Todo Handover dialogs so picking a pool, any of its models
// (primary, fallback, or multi-model channel models), and thinking effort live in one cohesive control.
import { useEffect, useMemo, useState } from "react";
import type { NewAgentSlotProps } from "../../core/module-host";
import { currentLanguage, t } from "../../i18n";
import { api } from "../../lib/api";
import { readExecutionCatalog, type ExecutionCatalog } from "../../lib/execution";
import { executionPools, type ExecutionPoolView } from "../../lib/execution-pools";
import type { ModelConfigurationBody } from "../../lib/model-config";
import { buildPoolOptions, concreteModelForPoolChoice, POOL_EFFORT_LABELS } from "../../lib/pool-picker";
import { navigate } from "../../lib/router";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ProviderMark } from "../../ui/model-panel/ProviderMark";

function resolveDefaultAgentPoolId(
  cfg: ModelConfigurationBody | null,
  pools: readonly ExecutionPoolView[],
): string {
  const byId = new Set(pools.map((p) => p.id));
  const purposes = cfg?.purposes ?? [];
  const readPool = (id: string) => {
    const found = purposes.find((p) => p.id === id);
    const val = (found?.pool ?? "").trim();
    return val && byId.has(val) ? val : "";
  };
  return readPool("agent.new") || readPool("assistant.main") || readPool("assistant") || pools[0]?.id || "";
}

export function NewAgentPoolChoice({ open, machineId, offer }: NewAgentSlotProps) {
  const [nodePools, setNodePools] = useState<ExecutionPoolView[]>([]);
  const [execCatalog, setExecCatalog] = useState<ExecutionCatalog | null>(null);
  const [defaultPoolId, setDefaultPoolId] = useState("");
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
    Promise.all([
      executionPools().catch(() => null),
      api<ModelConfigurationBody>("/model-config").catch(() => null),
    ]).then(([poolRes, cfg]) => {
      if (!live) return;
      const pools = (poolRes?.pools ?? []).filter((p) => (p.kind || "node") === "node");
      setNodePools(pools);
      setDefaultPoolId(resolveDefaultAgentPoolId(cfg, pools));
    });
    return () => {
      live = false;
    };
  }, [open]);

  useEffect(() => {
    if (!open) return;
    let live = true;
    readExecutionCatalog(machineId || undefined)
      .then((cat) => {
        if (live) setExecCatalog(cat);
      })
      .catch(() => {
        if (live) setExecCatalog(null);
      });
    return () => {
      live = false;
    };
  }, [open, machineId]);

  const poolOptions = useMemo(
    () => buildPoolOptions(nodePools, { execCatalog, expandChannelModels: true }),
    [nodePools, execCatalog],
  );

  const defaultPoolOption = useMemo(
    () => (defaultPoolId ? poolOptions.find((o) => o.id === defaultPoolId) ?? null : poolOptions[0] ?? null),
    [defaultPoolId, poolOptions],
  );

  const effectivePoolOption = useMemo(
    () => (selectedPool ? poolOptions.find((o) => o.id === selectedPool) ?? null : defaultPoolOption),
    [selectedPool, poolOptions, defaultPoolOption],
  );

  const activePoolChoice = useMemo(() => {
    if (!effectivePoolOption) return null;
    if (selectedPoolModelKey) {
      const hit = effectivePoolOption.models.find((m) => m.key === selectedPoolModelKey);
      if (hit) return hit;
    }
    return effectivePoolOption.models[0] ?? null;
  }, [effectivePoolOption, selectedPoolModelKey]);

  const hasExplicitOverride = Boolean(selectedPool || selectedPoolModelKey || selectedPoolEffort);

  useEffect(() => {
    if (!open || !effectivePoolOption || !hasExplicitOverride) {
      offer(undefined);
      return;
    }
    const eff = selectedPoolEffort || activePoolChoice?.effort || "";
    const poolModel = activePoolChoice ? concreteModelForPoolChoice(activePoolChoice, eff) : undefined;
    offer({
      pool: effectivePoolOption.id,
      stickyMachine: machineId || undefined,
      launcher: "",
      ...(poolModel ? { model: poolModel } : {}),
      ...(eff ? { effort: eff } : {}),
      displayLauncher: effectivePoolOption.name,
      displayEngine: activePoolChoice?.engine || effectivePoolOption.engine,
      displayModel: activePoolChoice?.baseModel || poolModel,
    });
  }, [open, effectivePoolOption, hasExplicitOverride, machineId, activePoolChoice, selectedPoolEffort, offer]);

  const zh = currentLanguage() !== "en";

  return (
    <div
      data-testid="new-agent-pool-card"
      className="space-y-2.5 rounded-control border border-hairline bg-surface/70 p-3"
    >
      <div className="flex items-center justify-between gap-2">
        <span className="text-[12px] font-medium text-ink-2">
          {zh ? "能力池与模型" : "Execution pool & model" /* i18n-ignore */}
        </span>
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
          setSelectedPoolModelKey("");
          setSelectedPoolEffort("");
        }}
        className="h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)]"
      >
        <option value="">
          {defaultPoolOption
            ? (zh ? `默认能力池（${defaultPoolOption.name}）` : `Default pool (${defaultPoolOption.name})`)
            : (zh ? "默认能力池（跟随默认 Agent）" : "Default pool (follow Default Agent)") /* i18n-ignore */}
        </option>
        {nodePools.map((p) => (
          <option key={p.id} value={p.id}>
            {p.name || p.id} ({p.ready_machines.length > 0 ? t("execution.pool_short_ready", { count: p.ready_machines.length }) : t("execution.pool_short_auto")})
          </option>
        ))}
      </select>

      {effectivePoolOption && effectivePoolOption.models.length > 0 && (
        <div className="space-y-2 pt-0.5" data-testid="new-agent-pool-models">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[11px] font-medium text-ink-3">
              {zh ? `模型（${effectivePoolOption.models.length}）` : `Model (${effectivePoolOption.models.length})` /* i18n-ignore */}
            </span>
            {activePoolChoice && (
              <span className="truncate font-mono text-[11px] text-ink-3">
                {activePoolChoice.baseModel}
              </span>
            )}
          </div>
          <div className="flex max-h-36 flex-wrap gap-1.5 overflow-y-auto pr-0.5">
            {effectivePoolOption.models.map((choice) => {
              const picked = activePoolChoice?.key === choice.key;
              return (
                <button
                  key={choice.key}
                  type="button"
                  data-testid="new-agent-pool-model-choice"
                  aria-pressed={picked}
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
                  {(choice.source === "primary" || choice.source === "fallback") && (
                    <span className={cx("font-sans text-[10px]", picked ? "opacity-80" : "text-ink-3")}>
                      {choice.source === "primary"
                        ? (zh ? "主选" : "Primary") // i18n-ignore
                        : (zh ? "备选" : "Fallback") // i18n-ignore
                      }
                    </span>
                  )}
                </button>
              );
            })}
          </div>

          {activePoolChoice && activePoolChoice.efforts.length > 0 && (
            <div className="flex flex-wrap items-center justify-between gap-2 border-t border-hairline/70 pt-2">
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
