import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { agentId, agentName } from "../../lib/agent-kind";
import { t } from "../../i18n";
import { api, ApiError, errorText } from "../../lib/api";
import { prepareConversationSwitch, submitConversationSwitch } from "../../lib/conversation-switch";
import { isRevisionConflict, type ChannelConfig, type ExecutionCatalog } from "../../lib/execution";
import {
  deleteExecutionPool,
  eligibleProvidersForPurpose,
  formatReadablePurposeBinding,
  isPoolCompatibleWithPurpose,
  requiredPoolKindForPurpose,
  resolveExecutionPool,
  rollbackExecutionPools,
  saveExecutionPool,
  saveSlotPool,
  slotPoolId,
  type ExecutionPoolCatalogView,
  type ExecutionPoolResolveResult,
  type ExecutionPoolSlotSpec,
  type ExecutionPoolView,
  type ExecutionTopologyView,
} from "../../lib/execution-pools";
import { ago } from "../../lib/format";
import type { ModelConfigurationBody, ModelPurpose } from "../../lib/model-config";
import { saveModelPurpose } from "../../lib/model-config-execution";
import { typedModelProblem } from "../../lib/model-id-input";
import { getSession, refreshAssistant, useStore } from "../../lib/store";
import type { Machine, ModelPick, Session } from "../../lib/types";
import { Button, cx, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ProviderMark } from "../../ui/model-panel/ProviderMark";
import { effectiveSlotPool } from "../../lib/pool-slots";
import { poolSelectClass } from "../../ui/pool-panel";
import { PoolSlotsBoard, poolSlotsSummary, PoolUsageBadge, PoolUsedByLine, SlotRow, usePoolSlots } from "./PoolSlotsBoard";
import {
  ALL_MACHINES_SCOPE,
  availableCliTools,
  buildPurposePatch,
  clampPullMachineScope,
  classifyPool,
  classifyPoolModelFetchError,
  CONCURRENCY_CHOICES,
  defaultPullMachineForTool,
  discoverGatewayModels,
  discoverNativeModels,
  displayModelForSelected,
  draftToPoolConfig,
  EFFORT_LABELS,
  effortsForRoute,
  emptyPoolDraft,
  foldChannelModels,
  formatPoolModelFetchIssue,
  gatewayRuntimesForChannel,
  inferEngine,
  localModelsCacheKey,
  nativeMachinesForTool,
  PERMISSION_MODES,
  poolPrimaryEngine,
  poolSubtitle,
  poolToDraft,
  resolveConcreteModelForEffort,
  resolveRouteModelCatalog,
  rewriteModelsForEffort,
  routeModels,
  switchRouteCliTool,
  switchRouteProvider,
  switchRouteSource,
  type FoldedModelOption,
  type LiveNativeModelsEntry,
  type PoolCategory,
  type PoolDraft,
  type PoolModelFetchIssue,
  type RouteDraft,
  type RouteSource,
} from "./helpers";

const inputCls =
  "h-9 w-full rounded-control bg-field px-3 text-[13px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

const selectCls =
  "h-8 rounded-control border border-hairline bg-surface px-2.5 text-[12.5px] text-ink outline-none focus:border-[var(--accent)]";

interface Props {
  poolCatalog: ExecutionPoolCatalogView | null;
  execCatalog: ExecutionCatalog | null;
  managedChannels: readonly ChannelConfig[];
  topology: ExecutionTopologyView | null;
  modelConfig: ModelConfigurationBody | null;
  routingPools?: { triagePoolId?: string; namingPoolId?: string } | null;
  machines: readonly Machine[];
  initialPoolId?: string | null;
  createPreset?: (Parameters<typeof emptyPoolDraft>[0] & { nonce: number }) | null;
  onReload: () => Promise<void>;
  onOpenProviders: () => void;
  onOpenTopology: () => void;
}

type FilterKind = "all" | PoolCategory;

export function PoolsStudioView({
  poolCatalog,
  execCatalog,
  managedChannels,
  topology,
  modelConfig,
  routingPools,
  machines,
  initialPoolId,
  createPreset,
  onReload,
  onOpenProviders,
  onOpenTopology,
}: Props) {
  const pools = useMemo(() => poolCatalog?.pools ?? [], [poolCatalog]);
  const rollbacks = useMemo(() => poolCatalog?.rollbacks ?? [], [poolCatalog]);
  const providers = useMemo(() => modelConfig?.providers ?? [], [modelConfig]);
  const purposes = useMemo(() => modelConfig?.purposes ?? [], [modelConfig]);
  const slotCtx = useMemo(() => ({ purposes, routing: routingPools ?? null }), [purposes, routingPools]);
  const poolSlots = usePoolSlots(slotCtx);

  const [filter, setFilter] = useState<FilterKind>("all");
  const [selectedId, setSelectedId] = useState<string | null>(initialPoolId ?? null);
  // The detail pane shows a pool's editor, or the "Where pools are used" page opened from the top of the list.
  const [showUsage, setShowUsage] = useState(false);
  const [draft, setDraft] = useState<PoolDraft | null>(null);
  const [dirty, setDirty] = useState(false);
  const [busy, setBusy] = useState(false);
  const [slotBusy, setSlotBusy] = useState<string | null>(null);
  const [confirmDelete, setConfirmDelete] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [resolveBusy, setResolveBusy] = useState(false);
  const [resolveResult, setResolveResult] = useState<ExecutionPoolResolveResult | null>(null);
  const [liveGatewayModels, setLiveGatewayModels] = useState<Record<string, string[]>>({});
  const [liveLocalModels, setLiveLocalModels] = useState<Record<string, LiveNativeModelsEntry>>({});
  const [fetchingGateway, setFetchingGateway] = useState<string | null>(null);
  const [fetchingLocal, setFetchingLocal] = useState<Record<string, boolean>>({});
  const [fetchIssues, setFetchIssues] = useState<Record<string, PoolModelFetchIssue>>({});
  const [modelInput, setModelInput] = useState<Record<number, string>>({});
  const [modelSearch, setModelSearch] = useState<Record<number, string>>({});
  const [routeMachineScope, setRouteMachineScope] = useState<Record<number, string>>({});
  const [expandedCLIGateways, setExpandedCLIGateways] = useState<Record<string, boolean>>({});
  const [pendingMainSwitch, setPendingMainSwitch] = useState<{
    session: Session;
    pick: ModelPick;
    poolLabel: string;
    fromEngine: string;
    toEngine: string;
  } | null>(null);
  const [switchingMain, setSwitchingMain] = useState(false);
  const assistantInfo = useStore((s) => s.assistant);
  const autoFetchedKeysRef = useRef<Set<string>>(new Set());

  const cliTools = useMemo(() => availableCliTools(execCatalog), [execCatalog]);

  const onlineMachines = useMemo(() => {
    const map = new Map<string, { id: string; name: string; online: boolean }>();
    for (const m of machines) {
      map.set(m.id, { id: m.id, name: m.name || m.id, online: Boolean(m.online) });
    }
    for (const r of execCatalog?.machines ?? []) {
      const existing = map.get(r.machine);
      map.set(r.machine, {
        id: r.machine,
        name: existing?.name || r.name || r.machine,
        online: Boolean(r.online),
      });
    }
    return Array.from(map.values());
  }, [machines, execCatalog]);

  const totalMachineCount = onlineMachines.length;

  const filteredPools = useMemo(() => {
    if (filter === "all") return pools;
    return pools.filter((p) => classifyPool(p) === filter);
  }, [pools, filter]);

  const selectedPool: ExecutionPoolView | undefined = useMemo(
    () => (selectedId ? pools.find((p) => p.id === selectedId) : undefined),
    [pools, selectedId],
  );

  // Open pre-filled new pool when triggered from Providers view.
  useEffect(() => {
    if (!createPreset) return;
    setShowUsage(false);
    setSelectedId(null);
    setDraft(emptyPoolDraft(createPreset));
    setDirty(true);
    setConfirmDelete(false);
    setResolveResult(null);
    setRouteMachineScope({});
  }, [createPreset]);

  // Sync initial selection when pools load or initialPoolId changes.
  useEffect(() => {
    if (initialPoolId && pools.some((p) => p.id === initialPoolId)) {
      const target = pools.find((p) => p.id === initialPoolId)!;
      setSelectedId(target.id);
      setDraft(poolToDraft(target));
      setDirty(false);
      setResolveResult(null);
      setConfirmDelete(false);
      setRouteMachineScope({});
      return;
    }
    if (!draft && pools.length > 0) {
      const first = pools[0]!;
      setSelectedId(first.id);
      setDraft(poolToDraft(first));
      setDirty(false);
    }
  }, [initialPoolId, pools, draft]);

  const selectPool = (pool: ExecutionPoolView) => {
    setShowUsage(false);
    setSelectedId(pool.id);
    setDraft(poolToDraft(pool));
    setDirty(false);
    setConfirmDelete(false);
    setResolveResult(null);
    setRouteMachineScope({});
  };

  const startNewPool = (preset?: Parameters<typeof emptyPoolDraft>[0]) => {
    setShowUsage(false);
    setSelectedId(null);
    setDraft(emptyPoolDraft(preset));
    setDirty(true);
    setConfirmDelete(false);
    setResolveResult(null);
    setRouteMachineScope({});
  };

  const patchDraft = (patch: Partial<PoolDraft>) => {
    setDraft((prev) => (prev ? { ...prev, ...patch } : prev));
    setDirty(true);
  };

  const patchRoute = (idx: number, patch: Partial<RouteDraft>) => {
    setDraft((prev) => {
      if (!prev) return prev;
      const routes = prev.routes.map((r, i) => (i === idx ? { ...r, ...patch } : r));
      return { ...prev, routes };
    });
    setDirty(true);
  };

  const addRoute = () => {
    setDraft((prev) => {
      if (!prev) return prev;
      const next: RouteDraft = {
        source: prev.kind === "api" ? "gateway" : managedChannels.length > 0 ? "gateway" : "local",
        cliTool: prev.kind === "api" ? "" : "claude",
        provider: managedChannels[0]?.name ?? "",
        model: "",
        effort: "",
        launcher: "",
        speed: "",
        permissionMode: "",
      };
      return { ...prev, routes: [...prev.routes, next] };
    });
    setDirty(true);
  };

  const removeRoute = (idx: number) => {
    setDraft((prev) => {
      if (!prev || prev.routes.length <= 1) return prev;
      return { ...prev, routes: prev.routes.filter((_, i) => i !== idx) };
    });
    setDirty(true);
  };

  const explicitMachines = useMemo(
    () => (draft?.kind === "node" && draft.memberMode === "explicit" ? draft.machines : undefined),
    [draft?.kind, draft?.memberMode, draft?.machines],
  );
  const explicitMachinesKey = useMemo(
    () => (explicitMachines ? [...explicitMachines].sort().join(",") : ""),
    [explicitMachines],
  );

  const effectiveMachineScopeForRoute = useCallback(
    (idx: number, cliTool: string): string => {
      const opts = nativeMachinesForTool(execCatalog, onlineMachines, cliTool, explicitMachines);
      const fallback = defaultPullMachineForTool(execCatalog, onlineMachines, cliTool, explicitMachines);
      return clampPullMachineScope(routeMachineScope[idx], opts, fallback);
    },
    [execCatalog, onlineMachines, explicitMachines, routeMachineScope],
  );

  const handleFetchLocalModels = useCallback(
    async (
      cliTool: string,
      opts: { auto?: boolean; refresh?: boolean; machineScope?: string; machines?: readonly string[] } = {},
    ) => {
      const rt = cliTool.trim();
      if (!rt) return;
      const scope =
        opts.machineScope ??
        (opts.machines?.length === 1 ? opts.machines[0]! : ALL_MACHINES_SCOPE);
      const cacheKey = localModelsCacheKey(rt, scope);
      const issueKey = `local:${cacheKey}`;
      const reqMachines =
        scope && scope !== ALL_MACHINES_SCOPE
          ? [scope]
          : opts.machines?.length
            ? [...opts.machines]
            : undefined;
      setFetchingLocal((prev) => ({ ...prev, [cacheKey]: true }));
      try {
        const res = await discoverNativeModels(rt, {
          machines: reqMachines,
          refresh: opts.refresh ?? true,
        });
        if (res.models.length > 0 || res.gatewayModels.length > 0) {
          setLiveLocalModels((prev) => {
            const next: Record<string, LiveNativeModelsEntry> = {
              ...prev,
              [cacheKey]: {
                models: res.models,
                gatewayModels: res.gatewayModels,
                machines: res.machines,
                machineGroups: res.machineGroups,
              },
            };
            if (res.machineGroups?.length) {
              for (const g of res.machineGroups) {
                next[localModelsCacheKey(rt, g.machine_id)] = {
                  models: g.models ?? [],
                  gatewayModels: g.gateway_models ?? [],
                  machines: [g.machine_id],
                  machineGroups: [g],
                };
              }
            } else if (res.byMachine) {
              for (const [mid, list] of Object.entries(res.byMachine)) {
                if (list.length > 0) {
                  next[localModelsCacheKey(rt, mid)] = { models: list, machines: [mid] };
                }
              }
            }
            return next;
          });
          setFetchIssues((prev) => {
            if (!prev[issueKey]) return prev;
            const next = { ...prev };
            delete next[issueKey];
            return next;
          });
          if (!opts.auto) {
            const foldedCount = foldChannelModels(res.models).length;
            const gwCount = foldChannelModels(res.gatewayModels).length;
            const fromText = res.machines.length
              ? `（来自 ${res.machines.map((id) => onlineMachines.find((m) => m.id === id)?.name || id).join("、")}）`
              : "";
            const gwText = gwCount > 0 ? `，另检测到 ${gwCount} 个 CLI 网关模型已单独分组` : "";
            toast(`已从本机登录态拉取 ${foldedCount} 个原生模型${gwText}${fromText}`, "ok");
          }
        } else {
          const issue: PoolModelFetchIssue = {
            kind: "native_auth_or_empty",
            detail: res.reason || "",
          };
          setFetchIssues((prev) => ({ ...prev, [issueKey]: issue }));
          if (!opts.auto) {
            toast(formatPoolModelFetchIssue(issue), "error");
          }
        }
      } catch (e) {
        const issue = classifyPoolModelFetchError(e);
        setFetchIssues((prev) => ({ ...prev, [issueKey]: issue }));
        if (!opts.auto) {
          toast(formatPoolModelFetchIssue(issue), "error");
        }
      } finally {
        setFetchingLocal((prev) => ({ ...prev, [cacheKey]: false }));
      }
    },
    [onlineMachines],
  );

  const handleFetchRouteModels = useCallback(
    async (channelName: string, opts: { auto?: boolean } = {}) => {
      const ch = managedChannels.find((c) => c.name === channelName);
      if (!ch) return;
      const issueKey = `gateway:${channelName}`;
      const alias =
        ch.aliases?.[0]?.launcher ||
        execCatalog?.aliases?.find((a) => a.spec.channel === ch.name)?.launcher;
      setFetchingGateway(channelName);
      try {
        const res = await discoverGatewayModels({
          baseUrl: ch.base_url,
          storedBaseUrl: ch.base_url,
          storedAlias: alias,
          endpoints: ch.endpoints,
        });
        if (res.error) {
          const errObj = res.code
            ? new ApiError(res.code === "quota_exhausted" ? 429 : 400, res.error, { code: res.code, error: res.error })
            : new Error(res.error);
          const issue = classifyPoolModelFetchError(errObj);
          setFetchIssues((prev) => ({ ...prev, [issueKey]: issue }));
          if (!opts.auto) {
            toast(formatPoolModelFetchIssue(issue), "error");
          }
        } else {
          const ids = res.models.map((m) => m.id);
          setLiveGatewayModels((prev) => ({ ...prev, [channelName]: ids }));
          setFetchIssues((prev) => {
            if (!prev[issueKey]) return prev;
            const next = { ...prev };
            delete next[issueKey];
            return next;
          });
          if (!opts.auto) {
            if (ids.length === 0) {
              const issue: PoolModelFetchIssue = { kind: "gateway_error", detail: "网关返回了空的模型列表" };
              setFetchIssues((prev) => ({ ...prev, [issueKey]: issue }));
              toast(formatPoolModelFetchIssue(issue), "error");
            } else {
              toast(`已从「${ch.display_name || ch.name}」拉取 ${ids.length} 个模型`, "ok");
            }
          }
        }
      } catch (e) {
        const issue = classifyPoolModelFetchError(e);
        setFetchIssues((prev) => ({ ...prev, [issueKey]: issue }));
        if (!opts.auto) {
          toast(formatPoolModelFetchIssue(issue), "error");
        }
      } finally {
        setFetchingGateway(null);
      }
    },
    [managedChannels, execCatalog],
  );

  // Auto-fetch models per selected machine for local sign-in routes (and unpopulated gateways) when missing from cache.
  const routeTargetsKey = useMemo(
    () =>
      (draft?.routes ?? [])
        .map((r, idx) =>
          r.source === "local"
            ? `local:${r.cliTool}@${effectiveMachineScopeForRoute(idx, r.cliTool)}`
            : r.source === "gateway"
              ? `gateway:${r.provider}`
              : "",
        )
        .filter(Boolean)
        .join("|"),
    [draft?.routes, effectiveMachineScopeForRoute],
  );

  useEffect(() => {
    if (!draft) return;
    draft.routes.forEach((route, idx) => {
      if (route.source === "local" && route.cliTool) {
        const scope = effectiveMachineScopeForRoute(idx, route.cliTool);
        const cacheKey = localModelsCacheKey(route.cliTool, scope || ALL_MACHINES_SCOPE);
        const fetchGuardKey = `local:${cacheKey}\u0000${explicitMachinesKey}`;
        if (autoFetchedKeysRef.current.has(fetchGuardKey)) return;
        const entry = liveLocalModels[cacheKey];
        const hasLive = Boolean(
          entry &&
            (entry.models.length > 0 || (entry.gatewayModels?.length ?? 0) > 0) &&
            (scope !== ALL_MACHINES_SCOPE || (entry.machineGroups?.length ?? 0) > 0),
        );
        if (hasLive) return;
        autoFetchedKeysRef.current.add(fetchGuardKey);
        void handleFetchLocalModels(route.cliTool, {
          auto: true,
          refresh: false,
          machineScope: scope || ALL_MACHINES_SCOPE,
          machines: scope && scope !== ALL_MACHINES_SCOPE ? [scope] : explicitMachines,
        });
      } else if (route.source === "gateway" && route.provider) {
        const key = `gateway:${route.provider}`;
        if (autoFetchedKeysRef.current.has(key)) return;
        const catalogInfo = resolveRouteModelCatalog(
          route,
          managedChannels,
          execCatalog,
          liveLocalModels,
          liveGatewayModels,
        );
        if (catalogInfo.live) return;
        autoFetchedKeysRef.current.add(key);
        void handleFetchRouteModels(route.provider, { auto: true });
      }
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [routeTargetsKey, explicitMachinesKey, execCatalog, managedChannels]);

  const handleSave = async () => {
    if (!draft) return;
    if (!draft.name.trim() && !draft.id.trim()) {
      toast("请填写能力池名称", "error");
      return;
    }
    if (draft.kind === "api" && draft.routes.some((r) => !r.provider.trim())) {
      toast("纯 API 池需要选择一个提供商 / 网关", "error");
      return;
    }
    for (const r of draft.routes) {
      for (const m of routeModels(r)) {
        const problem = typedModelProblem(m);
        if (problem) {
          toast(`模型 ID「${m}」不合法：${problem}`, "error");
          return;
        }
      }
    }
    setBusy(true);
    try {
      const existingIds = new Set(pools.map((p) => p.id));
      const cfg = draftToPoolConfig(draft, existingIds);
      const res = await saveExecutionPool(cfg, poolCatalog?.revision);
      toast(`已保存能力池「${cfg.name || cfg.id}」`, "ok");
      setSelectedId(res.pool?.id || cfg.id);
      setDirty(false);
      await onReload();
      // Re-hydrate draft from fresh server view if returned
      if (res.pool) {
        setDraft(
          poolToDraft({
            ...res.pool,
            ready_machines: selectedPool?.ready_machines ?? [],
            active_tasks: selectedPool?.active_tasks ?? 0,
            available_slots: selectedPool?.available_slots ?? 0,
          }),
        );
      }
    } catch (e) {
      if (isRevisionConflict(e)) {
        toast("能力池配置已被其他操作更新，已刷新最新状态", "error");
        await onReload();
      } else {
        toast(errorText(e), "error");
      }
    } finally {
      setBusy(false);
    }
  };

  const handleDelete = async () => {
    if (!selectedPool || poolCatalog == null) return;
    setBusy(true);
    try {
      await deleteExecutionPool(selectedPool.id, poolCatalog.revision);
      toast(`已删除能力池「${selectedPool.name || selectedPool.id}」`, "ok");
      setSelectedId(null);
      setDraft(null);
      setDirty(false);
      setConfirmDelete(false);
      setResolveResult(null);
      await onReload();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const handleResolve = async () => {
    if (!selectedPool) {
      toast("请先保存能力池后再测试分配", "error");
      return;
    }
    setResolveBusy(true);
    try {
      const res = await resolveExecutionPool({ pool: selectedPool.id });
      setResolveResult(res);
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setResolveBusy(false);
    }
  };

  const handleRollback = async (rev?: number) => {
    setBusy(true);
    try {
      await rollbackExecutionPools(rev);
      toast("已回滚能力池配置", "ok");
      setDraft(null);
      setDirty(false);
      await onReload();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const findTargetPurposes = (spec: ExecutionPoolSlotSpec): ModelPurpose[] =>
    spec.purposeIds
      .map((id) => purposes.find((p) => p.id === id))
      .filter((p): p is ModelPurpose => Boolean(p));

  const findPrimaryPurpose = (spec: ExecutionPoolSlotSpec): ModelPurpose | undefined => findTargetPurposes(spec)[0];

  // A slot stores a pool reference the server resolves at every start; a provider picked directly clears it and sets
  // the purposes' own model settings, which are what runs with no pool.
  const handleSlotChange = async (spec: ExecutionPoolSlotSpec, value: string) => {
    const label = t(spec.labelKey);
    const targets = findTargetPurposes(spec);
    const primary = targets[0];
    const poolOnlyRoutingSlot = spec.purposeIds.length === 0;
    if (!primary && !poolOnlyRoutingSlot) {
      toast(t("execution.pool_slot_unavailable"), "error");
      return;
    }
    setSlotBusy(spec.id);
    try {
      let appliedPool: ExecutionPoolView | undefined;
      let appliedProvider = "";
      if (value.startsWith("pool:")) {
        const poolId = value.slice("pool:".length);
        const pool = pools.find((p) => p.id === poolId);
        if (!pool) return;
        if (!isPoolCompatibleWithPurpose(pool, primary, spec.requiredKind)) {
          toast(t(spec.requiredKind === "api" ? "execution.pool_slot_api_only" : "execution.pool_slot_node_only", { slot: label }), "error");
          return;
        }
        await saveSlotPool(spec, poolId, purposes);
        appliedPool = pool;
      } else {
        if (slotPoolId(spec, purposes, routingPools?.triagePoolId, routingPools?.namingPoolId)) {
          await saveSlotPool(spec, "", purposes);
        }
        if (value.startsWith("provider:") && !poolOnlyRoutingSlot) {
          const providerId = value.slice("provider:".length);
          if (!eligibleProvidersForPurpose(primary, providers, spec.requiredKind).some((p) => p.id === providerId)) {
            toast(t("execution.pool_slot_provider_incompatible", { slot: label }), "error");
            return;
          }
          // The pool write moved the record's revision: patch from the purposes as they are now.
          const fresh = new Map(((await api<ModelConfigurationBody>("/model-config")).purposes ?? []).map((p) => [p.id, p]));
          for (const purpose of targets) {
            await saveModelPurpose(fresh.get(purpose.id) ?? purpose, buildPurposePatch(fresh.get(purpose.id) ?? purpose, { providerId, model: "", effort: "", permissionMode: "" }));
          }
          appliedProvider = providerId;
        }
      }
      toast(t("execution.pool_slot_saved", { slot: label }), "ok");

      // If the Main Chat slot switched to a different engine than the currently running main conversation,
      // offer an immediate one-click connection switch instead of leaving the next chat send to fail with 400.
      const poolLauncher = appliedPool ? appliedPool.candidates?.[0]?.launcher || appliedPool.launcher || "" : "";
      const firstSpec = appliedPool ? appliedPool.candidates?.[0]?.spec ?? appliedPool.spec : undefined;
      const targetLauncher = (appliedProvider || (poolLauncher ? `launcher.${poolLauncher}` : "")).replace(/^launcher\./, "");
      if (spec.id === "chat" && targetLauncher) {
        const assistant = assistantInfo;
        const mainSession =
          assistant?.machine_id && assistant?.main ? getSession(assistant.machine_id, assistant.main) : undefined;
        const targetEngine = agentId(
          appliedPool ? poolPrimaryEngine(appliedPool) : providers.find((p) => p.id === appliedProvider)?.agent || targetLauncher,
        );
        const currentEngine = mainSession?.agent ? agentId(mainSession.agent) : "";
        if (mainSession && currentEngine && targetEngine && currentEngine !== targetEngine) {
          setPendingMainSwitch({
            session: mainSession,
            // The running conversation switches now to what the pool's first option runs; new starts resolve the pool.
            pick: {
              launcher: targetLauncher,
              ...(firstSpec?.runtime ? { runtime: firstSpec.runtime } : {}),
              ...(firstSpec?.channel ? { channel: firstSpec.channel } : {}),
              ...(firstSpec?.model ? { model: firstSpec.model } : {}),
              ...(firstSpec?.effort ? { effort: firstSpec.effort } : {}),
            },
            poolLabel: appliedPool?.name || appliedPool?.id || targetLauncher,
            fromEngine: agentName(currentEngine),
            toEngine: agentName(targetEngine),
          });
        } else {
          setPendingMainSwitch(null);
        }
      }

      await onReload();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setSlotBusy(null);
    }
  };

  const handleConfirmMainSwitch = async () => {
    if (!pendingMainSwitch || switchingMain) return;
    setSwitchingMain(true);
    try {
      const req = await prepareConversationSwitch(pendingMainSwitch.session, pendingMainSwitch.pick);
      await submitConversationSwitch(pendingMainSwitch.session, req);
      toast(`已发起主对话切换至「${pendingMainSwitch.poolLabel}」`, "ok");
      setPendingMainSwitch(null);
      void refreshAssistant().catch(() => {});
    } catch (e) {
      toast(`切换当前主对话失败：${errorText(e)}`, "error");
    } finally {
      setSwitchingMain(false);
    }
  };

  const draftPrimaryEngine = useMemo(() => {
    if (!draft) return "claude";
    const first = draft.routes[0];
    return inferEngine([first?.cliTool, first?.model, first?.provider, draft.name, draft.id]) || "claude";
  }, [draft]);

  const filterTabs: Array<{ id: FilterKind; label: string }> = [
    { id: "all", label: "全部" },
    { id: "hybrid", label: "混合" },
    { id: "local", label: "本机登录" },
    { id: "gateway", label: "网关" },
    { id: "api", label: "纯 API" },
  ];

  const renderSlotControl = (slot: ExecutionPoolSlotSpec) => {
    const label = t(slot.labelKey);
    if (!slot.write) {
      // A slot the hub keeps no pool for: it runs where the slot it follows runs.
      const followed = effectiveSlotPool(slot, slotCtx).poolId;
      const followedName = followed ? pools.find((p) => p.id === followed)?.name || followed : t("execution.pool_slot_no_pool");
      return (
        <SlotRow key={slot.id} slotId={slot.id} label={label} hint={t(slot.hintKey)} readOnly>
          <span className="text-[12.5px] text-ink-3">
            {t("execution.pool_slot_follows", { follows: t(slot.inheritKey ?? "execution.pool_slot_no_pool"), pool: followedName })}
          </span>
        </SlotRow>
      );
    }
    const poolOnlyRoutingSlot = slot.purposeIds.length === 0;
    const purpose = findPrimaryPurpose(slot);
    const needKind = purpose ? requiredPoolKindForPurpose(purpose) : slot.requiredKind;
    const poolId = slotPoolId(slot, purposes, routingPools?.triagePoolId, routingPools?.namingPoolId);
    const currentPool = pools.find((p) => p.id === poolId) ?? null;
    const ownProvider = purpose?.override?.provider || "";
    const allowedProviders = poolOnlyRoutingSlot ? [] : eligibleProvidersForPurpose(purpose, providers, slot.requiredKind);
    const currentVal = poolId
      ? `pool:${poolId}`
      : ownProvider && allowedProviders.some((p) => p.id === ownProvider) ? `provider:${ownProvider}` : "";
    const emptyText = t(slot.inheritKey ?? "execution.pool_slot_no_pool");
    const currentSummary = poolId
      ? currentPool?.name || poolId
      : poolOnlyRoutingSlot
        ? emptyText
        : formatReadablePurposeBinding(purpose, null, providers);
    const allowedPools = pools.filter((p) => isPoolCompatibleWithPurpose(p, purpose, slot.requiredKind));
    const newApiPool = () => startNewPool({ kind: "api", source: "gateway" });

    return (
      <SlotRow key={slot.id} slotId={slot.id} label={label} hint={t(slot.hintKey)} apiOnly={needKind === "api"}>
        {needKind === "api" && allowedPools.length === 0 && allowedProviders.length === 0 ? (
          <Button size="sm" tone="secondary" icon="plus" onClick={newApiPool}>
            {t("execution.pool_slot_new_api")}
          </Button>
        ) : (
          <>
            {needKind === "api" && allowedPools.length === 0 && (
              <Button size="sm" tone="quiet" icon="plus" onClick={newApiPool}>
                {t("execution.pool_slot_new_api_short")}
              </Button>
            )}
            <select
              aria-label={label}
              className={poolSelectClass}
              value={currentVal}
              disabled={slotBusy === slot.id || (!purpose && !poolOnlyRoutingSlot)}
              onChange={(e) => void handleSlotChange(slot, e.target.value)}
              title={t("execution.pool_slot_hint_current", { hint: t(slot.hintKey), current: currentSummary })}
            >
              <option value="">{emptyText}</option>
              {poolId && !currentPool && <option value={`pool:${poolId}`}>{poolId}</option>}
              {allowedPools.length > 0 && (
                <optgroup label={t(needKind === "api" ? "execution.pool_optgroup_api_pools" : "execution.pool_optgroup_node_pools")}>
                  {allowedPools.map((p) => (
                    <option key={p.id} value={`pool:${p.id}`}>
                      {p.name || p.id}
                    </option>
                  ))}
                </optgroup>
              )}
              {allowedProviders.length > 0 && (
                <optgroup label={t(needKind === "api" ? "execution.pool_optgroup_api_direct" : "execution.pool_optgroup_providers")}>
                  {allowedProviders.map((pr) => (
                    <option key={pr.id} value={`provider:${pr.id}`}>
                      {pr.name || pr.id}
                    </option>
                  ))}
                </optgroup>
              )}
            </select>
          </>
        )}
      </SlotRow>
    );
  };

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {/* Master-Detail Split Body */}
      <div className="flex min-h-0 flex-1 flex-col lg:flex-row">
        {/* Left Pool List */}
        <aside className="flex w-full shrink-0 flex-col border-b border-hairline bg-surface/35 lg:w-[272px] lg:border-r lg:border-b-0">
          <div className="border-b border-hairline p-2.5">
            <button
              type="button"
              data-testid="pool-usage-entry"
              aria-pressed={showUsage}
              onClick={() => setShowUsage(true)}
              className={cx(
                "flex w-full items-center gap-2.5 rounded-card px-2.5 py-2 text-left transition-colors",
                showUsage ? "bg-surface shadow-xs ring-1 ring-inset ring-[var(--hairline)]" : "hover:bg-hover/70",
              )}
            >
              <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-control bg-accent-tint text-accent-ink">
                <Icon name="link" size={15} />
              </span>
              <div className="min-w-0 flex-1">
                <div className="truncate text-[13px] font-medium text-ink">{t("execution.pool_board_title")}</div>
                <div className="truncate text-[11.5px] text-ink-3" data-testid="pool-usage-entry-summary">
                  {t("execution.pool_board_summary", poolSlotsSummary(poolSlots, slotCtx))}
                </div>
              </div>
              <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
            </button>
          </div>
          <div className="flex items-center justify-between px-4 pt-3.5 pb-2.5">
            <span className="text-[12.5px] font-medium text-ink-2">{pools.length} 个能力池</span>
            <Button size="sm" tone="primary" icon="plus" onClick={() => startNewPool()}>
              新建能力池
            </Button>
          </div>

          <div className="flex items-center gap-1 border-b border-hairline px-3 pb-2.5">
            {filterTabs.map((tab) => (
              <button
                key={tab.id}
                type="button"
                onClick={() => setFilter(tab.id)}
                className={cx(
                  "rounded-control px-2 py-1 text-[11.5px] font-medium transition-colors",
                  filter === tab.id ? "bg-surface text-ink shadow-xs ring-1 ring-inset ring-[var(--hairline)]" : "text-ink-3 hover:text-ink",
                )}
              >
                {tab.label}
              </button>
            ))}
          </div>

          <div className="flex-1 space-y-1 overflow-y-auto p-2.5">
            {filteredPools.length === 0 ? (
              <div className="rounded-card border border-dashed border-hairline px-3.5 py-6 text-center">
                <p className="text-[12.5px] text-ink-3">
                  {pools.length === 0 ? "还没有配置能力池" : "该分类下暂无能力池"}
                </p>
                {pools.length === 0 && (
                  <div className="mt-3 flex flex-col gap-1.5">
                    <Button
                      size="sm"
                      tone="secondary"
                      onClick={() => startNewPool({ name: "Claude 本机登录", source: "local", cliTool: "claude", model: "claude-sonnet-4-6" })}
                    >
                      快速创建本机 Claude 池
                    </Button>
                    <Button size="sm" tone="quiet" onClick={onOpenProviders}>
                      先去配置提供商 / 网关 →
                    </Button>
                  </div>
                )}
              </div>
            ) : (
              filteredPools.map((pool) => {
                const active = !showUsage && selectedId === pool.id && !draft?.isNew;
                const readyCount = pool.ready_machines?.length ?? 0;
                const isApi = pool.kind === "api";
                return (
                  <button
                    key={pool.id}
                    type="button"
                    onClick={() => selectPool(pool)}
                    className={cx(
                      "flex w-full items-center gap-2.5 rounded-card px-2.5 py-2 text-left transition-colors",
                      active
                        ? "bg-surface shadow-xs ring-1 ring-inset ring-[var(--hairline)]"
                        : "hover:bg-hover/70",
                    )}
                  >
                    <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-control bg-field">
                      <ProviderMark engine={poolPrimaryEngine(pool)} size={16} />
                    </span>
                    <div className="min-w-0 flex-1">
                      <div className="truncate text-[13px] font-medium text-ink">{pool.name || pool.id}</div>
                      <div className="truncate text-[11.5px] text-ink-3">{poolSubtitle(pool)}</div>
                    </div>
                    <div className="flex shrink-0 items-center gap-2 text-[11px] text-ink-3">
                      <PoolUsageBadge users={poolSlots.references.get(pool.id)} />
                      {!isApi && <span>{readyCount}/{totalMachineCount}</span>}
                      <span
                        className={cx(
                          "h-2 w-2 rounded-full",
                          isApi
                            ? "bg-purple-500"
                            : readyCount > 0
                              ? "bg-emerald-500"
                              : "border border-ink-3/60 bg-transparent",
                        )}
                      />
                    </div>
                  </button>
                );
              })
            )}
          </div>
        </aside>

        {/* Right Detail Editor */}
        <section className="min-h-0 flex-1 overflow-y-auto px-5 py-5 lg:px-8">
          {showUsage ? (
            <PoolSlotsBoard slots={poolSlots} ctx={slotCtx} pools={pools} renderBinding={renderSlotControl}>
              {pendingMainSwitch && (
                <div
                  role="status"
                  data-testid="pool-main-switch-banner"
                  className="mb-5 flex flex-wrap items-center justify-between gap-2 rounded-control border border-amber-500/35 bg-amber-500/10 px-3 py-2 text-[12px] text-ink"
                >
                  <span>
                    主对话默认池已切换为「{pendingMainSwitch.poolLabel}」（{pendingMainSwitch.toEngine}），但当前运行中的主对话仍在{" "}
                    {pendingMainSwitch.fromEngine}。需确认切换连接后才能直接用新引擎继续发送。
                  </span>
                  <div className="flex shrink-0 items-center gap-2">
                    <Button
                      size="sm"
                      tone="primary"
                      busy={switchingMain}
                      testId="pool-main-switch-confirm"
                      onClick={() => void handleConfirmMainSwitch()}
                    >
                      立即切换当前主对话
                    </Button>
                    <Button
                      size="sm"
                      tone="quiet"
                      disabled={switchingMain}
                      onClick={() => setPendingMainSwitch(null)}
                    >
                      稍后再说
                    </Button>
                  </div>
                </div>
              )}
            </PoolSlotsBoard>
          ) : !draft ? (
            <div className="mx-auto flex max-w-2xl flex-col items-center justify-center rounded-card border border-dashed border-hairline bg-surface/40 px-6 py-14 text-center">
              <Icon name="layers" size={26} className="text-ink-3" />
              <h3 className="mt-3 text-[15px] font-semibold text-ink">选择一个能力池或新建能力池</h3>
              <p className="mt-1.5 max-w-md text-[12.5px] text-ink-3">
                能力池将本机 CLI 登录态、API 网关提供商、默认模型与思考强度编排为统一的执行供给，供主对话、后台任务和子会话直接调用。
              </p>
              <div className="mt-5 flex flex-wrap justify-center gap-2">
                <Button tone="primary" icon="plus" onClick={() => startNewPool({ name: "Claude 本机登录", source: "local", cliTool: "claude", model: "claude-sonnet-4-6" })}>
                  新建本机登录能力池
                </Button>
                <Button tone="secondary" icon="plug" onClick={onOpenProviders}>
                  配置提供商与网关
                </Button>
                <Button tone="quiet" icon="hub" onClick={onOpenTopology}>
                  查看设备拓扑
                </Button>
              </div>
            </div>
          ) : (
            <div className="mx-auto max-w-3xl space-y-6">
              {/* Editor Header */}
              <div className="flex flex-wrap items-start justify-between gap-3 border-b border-hairline pb-4">
                <div className="flex min-w-0 flex-1 items-center gap-3">
                  <span className="flex h-10 w-10 shrink-0 items-center justify-center rounded-card bg-field shadow-inset-field">
                    <ProviderMark engine={draftPrimaryEngine} size={20} />
                  </span>
                  <div className="min-w-0 flex-1">
                    <input
                      className="w-full bg-transparent text-[17px] font-semibold text-ink outline-none placeholder:text-ink-3"
                      placeholder="输入能力池名称，例如 Claude 本机登录"
                      value={draft.name}
                      onChange={(e) => patchDraft({ name: e.target.value })}
                    />
                    <div className="mt-1 flex flex-wrap items-center gap-2 text-[12px] text-ink-3">
                      {draft.isNew ? (
                        <input
                          className="w-44 rounded-control bg-field px-2 py-0.5 font-mono text-[11.5px] text-ink outline-none placeholder:text-ink-3"
                          placeholder="自动生成 ID (slug)"
                          value={draft.id}
                          onChange={(e) => patchDraft({ id: e.target.value })}
                          spellCheck={false}
                        />
                      ) : (
                        <span className="font-mono text-[12px] text-ink-3">{draft.id}</span>
                      )}
                      <Pill>独立配置</Pill>
                      {dirty && (
                        <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[11px] font-medium text-amber-600 dark:text-amber-400">
                          有未保存更改
                        </span>
                      )}
                      {!draft.isNew && <PoolUsedByLine users={poolSlots.references.get(draft.id)} />}
                    </div>
                  </div>
                </div>

                <div className="flex shrink-0 items-center gap-2">
                  {!draft.isNew && (
                    <Button size="sm" tone="secondary" icon="play" busy={resolveBusy} onClick={() => void handleResolve()}>
                      测试分配
                    </Button>
                  )}
                  {!draft.isNew &&
                    (confirmDelete ? (
                      <>
                        <Button size="sm" tone="quiet" disabled={busy} onClick={() => setConfirmDelete(false)}>
                          取消
                        </Button>
                        <Button size="sm" tone="danger" busy={busy} onClick={() => void handleDelete()}>
                          确认删除
                        </Button>
                      </>
                    ) : (
                      <Button size="sm" tone="quiet" disabled={busy} onClick={() => setConfirmDelete(true)}>
                        <span className="text-red-500">删除</span>
                      </Button>
                    ))}
                  <Button size="sm" tone="primary" busy={busy} onClick={() => void handleSave()}>
                    保存更改
                  </Button>
                </div>
              </div>

              {/* Resolve Diagnostics Panel */}
              {resolveResult && (
                <div className="rounded-card border border-hairline bg-surface p-4 text-[12.5px]">
                  <div className="flex items-center justify-between">
                    <div className="flex items-center gap-2 font-medium text-ink">
                      <Icon name={resolveResult.verdict?.level === "blocked" ? "warning" : "check"} size={14} />
                      <span>分配诊断结果</span>
                      <Pill>{resolveResult.verdict?.level || "ok"}</Pill>
                    </div>
                    <button type="button" className="text-[11.5px] text-ink-3 hover:text-ink" onClick={() => setResolveResult(null)}>
                      收起
                    </button>
                  </div>
                  <div className="mt-2 grid grid-cols-1 gap-2 text-ink-2 sm:grid-cols-2">
                    <div>目标机器：<span className="font-mono text-ink">{resolveResult.machine || "纯 API（无机器）"}</span></div>
                    <div>命中方案：<span className="font-mono text-ink">#{resolveResult.candidate} / {resolveResult.of}</span></div>
                    <div>通道 / 模型：<span className="font-mono text-ink">{resolveResult.spec?.channel || "自动"} · {resolveResult.spec?.model || "默认"}</span></div>
                    <div>并发占用：<span className="font-mono text-ink">{resolveResult.active_tasks}{resolveResult.max_concurrent_tasks ? ` / ${resolveResult.max_concurrent_tasks}` : " / 不限"}</span></div>
                  </div>
                  {resolveResult.reason && <p className="mt-2 text-[12px] text-ink-3">{resolveResult.reason}</p>}
                </div>
              )}

              {/* 1. Pool Kind */}
              <div className="grid grid-cols-1 gap-3 sm:grid-cols-[170px_1fr]">
                <div>
                  <div className="text-[13px] font-medium text-ink">池子形态</div>
                  <p className="mt-0.5 text-[11.5px] leading-relaxed text-ink-3">
                    在机器上跑 Agent，可自由混排本机登录态与 API 网关
                  </p>
                </div>
                <div className="flex flex-wrap gap-2">
                  <button
                    type="button"
                    onClick={() => patchDraft({ kind: "node" })}
                    className={cx(
                      "inline-flex items-center gap-2 rounded-control border px-3.5 py-2 text-[12.5px] font-medium transition-colors",
                      draft.kind === "node"
                        ? "border-ink bg-surface text-ink shadow-xs"
                        : "border-hairline bg-field/60 text-ink-3 hover:text-ink",
                    )}
                  >
                    <Icon name="monitor" size={14} />
                    Agent 执行池
                  </button>
                  <button
                    type="button"
                    onClick={() =>
                      patchDraft({
                        kind: "api",
                        routes: draft.routes.map((r) => ({ ...r, source: "gateway", cliTool: "" })),
                      })
                    }
                    className={cx(
                      "inline-flex items-center gap-2 rounded-control border px-3.5 py-2 text-[12.5px] font-medium transition-colors",
                      draft.kind === "api"
                        ? "border-ink bg-surface text-ink shadow-xs"
                        : "border-hairline bg-field/60 text-ink-3 hover:text-ink",
                    )}
                  >
                    <Icon name="bolt" size={14} />
                    纯 API 池
                  </button>
                </div>
              </div>

              {/* 2. Supply Routes */}
              <div className="grid grid-cols-1 gap-3 border-t border-hairline pt-5 sm:grid-cols-[170px_1fr]">
                <div>
                  <div className="text-[13px] font-medium text-ink">供给方案</div>
                  <p className="mt-0.5 text-[11.5px] leading-relaxed text-ink-3">
                    支持混合编排多个来源，也支持不指定 CLI 工具按机器自动匹配
                  </p>
                </div>
                <div className="space-y-3">
                  {draft.routes.map((route, idx) => {
                    const isLocal = route.source === "local";
                    const isGateway = route.source === "gateway";
                    const machineOptions = isLocal && route.cliTool
                      ? nativeMachinesForTool(execCatalog, onlineMachines, route.cliTool, explicitMachines)
                      : [];
                    const activeMachineScope = isLocal && route.cliTool
                      ? effectiveMachineScopeForRoute(idx, route.cliTool)
                      : "";
                    const localCacheKey = isLocal && route.cliTool
                      ? localModelsCacheKey(route.cliTool, activeMachineScope || ALL_MACHINES_SCOPE)
                      : "";
                    const catalogInfo = resolveRouteModelCatalog(
                      route,
                      managedChannels,
                      execCatalog,
                      liveLocalModels,
                      liveGatewayModels,
                      activeMachineScope || ALL_MACHINES_SCOPE,
                    );
                    const quickOptions = catalogInfo.options;
                    const allRouteOptions =
                      catalogInfo.gatewayOptions.length > 0
                        ? [...quickOptions, ...catalogInfo.gatewayOptions]
                        : quickOptions;
                    const searchQuery = (modelSearch[idx] ?? "").trim().toLowerCase();
                    const filterOption = (opt: FoldedModelOption) => {
                      if (!searchQuery) return true;
                      if (opt.id.toLowerCase().includes(searchQuery)) return true;
                      if (opt.label.toLowerCase().includes(searchQuery)) return true;
                      return opt.concreteIds.some((cid) => cid.toLowerCase().includes(searchQuery));
                    };
                    const issueKey = isLocal && route.cliTool
                      ? `local:${localCacheKey}`
                      : isGateway && route.provider
                        ? `gateway:${route.provider}`
                        : "";
                    const fetchIssue = issueKey ? fetchIssues[issueKey] : undefined;
                    const isFetching =
                      (isLocal && Boolean(localCacheKey && fetchingLocal[localCacheKey])) ||
                      (isGateway && Boolean(route.provider && fetchingGateway === route.provider));
                    const gatewayRuntimes = isGateway && route.provider
                      ? gatewayRuntimesForChannel(route.provider, managedChannels, execCatalog)
                      : [];
                    const offeredCliTools =
                      isGateway && gatewayRuntimes.length > 0
                        ? cliTools.filter((tool) => gatewayRuntimes.includes(tool.id) || tool.id === route.cliTool)
                        : cliTools;
                    const visibleQuickOptions = quickOptions.filter(filterOption);
                    const sourceMachineNames = catalogInfo.machines.map(
                      (id) => onlineMachines.find((m) => m.id === id)?.name || id,
                    );
                    const activeMachineName =
                      activeMachineScope && activeMachineScope !== ALL_MACHINES_SCOPE
                        ? onlineMachines.find((m) => m.id === activeMachineScope)?.name || activeMachineScope
                        : "";
                    const modelSourceSummary = isFetching
                      ? isLocal
                        ? activeMachineName
                          ? `正在从 ${activeMachineName} 获取本机模型…`
                          : "正在自动获取本机登录态模型…"
                        : "正在拉取网关模型…"
                      : catalogInfo.live
                        ? isLocal
                          ? sourceMachineNames.length > 0
                            ? `已从 ${sourceMachineNames.join("、")} 获取 ${quickOptions.length} 个本机模型`
                            : `已加载 ${quickOptions.length} 个本机模型`
                          : `已加载 ${quickOptions.length} 个网关模型`
                        : "当前为参考预设，点击「拉取模型」获取实时列表";
                    const selectedModels = routeModels(route);
                    const effortChoices = effortsForRoute(selectedModels, allRouteOptions, route.cliTool);

                    return (
                      <div key={idx} className="space-y-3 rounded-card border border-hairline bg-surface/65 p-4">
                        <div className="flex flex-wrap items-center justify-between gap-2">
                          {/* Source switcher */}
                          <div className="inline-flex rounded-control bg-field p-0.5">
                            {(draft.kind === "api"
                              ? ([{ id: "gateway", label: "API 网关", icon: "web" }] as const)
                              : ([
                                  { id: "local", label: "本机登录态", icon: "monitor" },
                                  { id: "gateway", label: "API 网关", icon: "web" },
                                  { id: "auto", label: "自动匹配", icon: "sparkles" },
                                ] as const)
                            ).map((opt) => (
                              <button
                                key={opt.id}
                                type="button"
                                onClick={() => {
                                  const nextSource = opt.id as RouteSource;
                                  const nextRoute = switchRouteSource(route, nextSource, managedChannels, execCatalog, {
                                    machines: explicitMachines,
                                    machineScope: activeMachineScope || undefined,
                                    liveLocalModels,
                                    liveGatewayModels,
                                  });
                                  if (nextRoute !== route) {
                                    patchRoute(idx, nextRoute);
                                    setModelSearch((prev) => ({ ...prev, [idx]: "" }));
                                  }
                                }}
                                className={cx(
                                  "inline-flex items-center gap-1.5 rounded-control px-2.5 py-1 text-[12px] font-medium transition-colors",
                                  route.source === opt.id
                                    ? "bg-surface text-ink shadow-xs"
                                    : "text-ink-3 hover:text-ink",
                                )}
                              >
                                <Icon name={opt.icon} size={12} />
                                {opt.label}
                              </button>
                            ))}
                          </div>

                          {draft.routes.length > 1 && (
                            <div className="flex items-center gap-2 text-[11.5px] text-ink-3">
                              <span>方案 #{idx + 1}</span>
                              <button
                                type="button"
                                className="text-red-500 hover:underline"
                                onClick={() => removeRoute(idx)}
                              >
                                移除
                              </button>
                            </div>
                          )}
                        </div>

                        {/* Gateway provider selector */}
                        {route.source === "gateway" && (
                          <div className="flex items-center gap-2">
                            <select
                              className={cx(inputCls, "flex-1")}
                              value={route.provider}
                              onChange={(e) => {
                                const nextRoute = switchRouteProvider(route, e.target.value, managedChannels, execCatalog, {
                                  liveLocalModels,
                                  liveGatewayModels,
                                });
                                if (nextRoute !== route) {
                                  patchRoute(idx, nextRoute);
                                  setModelSearch((prev) => ({ ...prev, [idx]: "" }));
                                }
                              }}
                            >
                              <option value="">选择提供商 / API 网关…</option>
                              {managedChannels.map((ch) => (
                                <option key={ch.name} value={ch.name}>
                                  {ch.display_name || ch.name} ({ch.base_url})
                                </option>
                              ))}
                            </select>
                            <Button size="sm" tone="secondary" icon="plus" onClick={onOpenProviders}>
                              提供商
                            </Button>
                          </div>
                        )}

                        {/* CLI Engine selector (for node pools) */}
                        {draft.kind === "node" && (
                          <div className="flex flex-wrap gap-1.5">
                            {route.source !== "local" && (
                              <button
                                type="button"
                                onClick={() => {
                                  const nextRoute = switchRouteCliTool(route, "", managedChannels, execCatalog, {
                                    liveLocalModels,
                                    liveGatewayModels,
                                  });
                                  if (nextRoute !== route) patchRoute(idx, nextRoute);
                                }}
                                className={cx(
                                  "inline-flex items-center gap-1.5 rounded-control border px-2.5 py-1.5 text-[12px] font-medium transition-colors",
                                  !route.cliTool
                                    ? "border-ink bg-surface text-ink"
                                    : "border-hairline bg-field/50 text-ink-2 hover:text-ink",
                                )}
                              >
                                不指定（自动）
                              </button>
                            )}
                            {offeredCliTools.map((tool) => (
                              <button
                                key={tool.id}
                                type="button"
                                onClick={() => {
                                  const nextScope = effectiveMachineScopeForRoute(idx, tool.id);
                                  const nextRoute = switchRouteCliTool(route, tool.id, managedChannels, execCatalog, {
                                    machineScope: nextScope || undefined,
                                    liveLocalModels,
                                    liveGatewayModels,
                                  });
                                  if (nextRoute !== route) {
                                    patchRoute(idx, nextRoute);
                                    setModelSearch((prev) => ({ ...prev, [idx]: "" }));
                                  }
                                }}
                                className={cx(
                                  "inline-flex items-center gap-1.5 rounded-control border px-2.5 py-1.5 text-[12px] font-medium transition-colors",
                                  route.cliTool === tool.id
                                    ? "border-ink bg-surface text-ink"
                                    : "border-hairline bg-field/50 text-ink-2 hover:text-ink",
                                )}
                              >
                                <ProviderMark engine={tool.id} size={13} />
                                {tool.label}
                              </button>
                            ))}
                          </div>
                        )}

                        {/* Multi-model Primary + Fallback selector */}
                        {(() => {
                          const updateModels = (next: string[]) => {
                            const dedup = routeModels({ model: "", models: next });
                            const nextEffortChoices = effortsForRoute(dedup, allRouteOptions, route.cliTool).map((e) => e.id);
                            const nextEffort =
                              route.effort && nextEffortChoices.includes(route.effort) ? route.effort : "";
                            patchRoute(idx, { models: dedup, model: dedup[0] ?? "", effort: nextEffort });
                          };
                          const rawInput = (modelInput[idx] ?? "").trim();
                          const pendingParts = rawInput ? rawInput.split(/[,，\s]+/).map((s) => s.trim()).filter(Boolean) : [];
                          const inputProblem = pendingParts.map((p) => typedModelProblem(p)).find(Boolean) ?? "";
                          const addCustomModel = () => {
                            if (!pendingParts.length) return;
                            if (inputProblem) {
                              toast(inputProblem, "error");
                              return;
                            }
                            updateModels([...selectedModels, ...pendingParts]);
                            setModelInput((prev) => ({ ...prev, [idx]: "" }));
                          };
                          const optionSelectedIndex = (opt: FoldedModelOption): number =>
                            selectedModels.findIndex((m) => m === opt.id || opt.concreteIds.includes(m));
                          const toggleOption = (opt: FoldedModelOption) => {
                            const existingIdx = optionSelectedIndex(opt);
                            if (existingIdx >= 0) {
                              updateModels(
                                selectedModels.filter((x) => x !== opt.id && !opt.concreteIds.includes(x)),
                              );
                            } else {
                              const concrete = resolveConcreteModelForEffort(opt, route.effort);
                              updateModels([...selectedModels, concrete]);
                            }
                          };
                          const promotePrimary = (m: string) => {
                            updateModels([m, ...selectedModels.filter((x) => x !== m)]);
                          };
                          return (
                            <div className="space-y-2">
                              <div className="flex flex-wrap items-center justify-between gap-2">
                                <span className="text-[12px] font-medium text-ink-2">
                                  可选模型（主选 + 备选，共 {selectedModels.length} 个）
                                </span>
                                <span className="text-[11px] text-ink-3" data-testid={`pool-route-model-source-${idx}`}>
                                  {modelSourceSummary}
                                </span>
                              </div>

                              {/* Selected models ordered strip */}
                              {selectedModels.length > 0 && (
                                <div className="flex flex-wrap items-center gap-1.5 rounded-control bg-field/60 p-2">
                                  {selectedModels.map((m, mi) => {
                                    const shown = displayModelForSelected(m, allRouteOptions);
                                    const eng = inferEngine([shown.baseId, m]);
                                    const effortTag = shown.variantEffort
                                      ? EFFORT_LABELS[shown.variantEffort] ?? shown.variantEffort
                                      : "";
                                    return (
                                      <span
                                        key={m}
                                        title={shown.baseId !== m ? `${shown.baseId} (${m})` : m}
                                        className={cx(
                                          "inline-flex items-center gap-1.5 rounded-control border px-2 py-1 font-mono text-[11.5px]",
                                          mi === 0
                                            ? "border-ink bg-ink text-canvas"
                                            : "border-hairline bg-surface text-ink",
                                        )}
                                      >
                                        {eng && <ProviderMark engine={eng} size={11} />}
                                        <span className={cx("text-[10px] font-sans font-medium", mi === 0 ? "opacity-80" : "text-ink-3")}>
                                          {mi === 0 ? "主选" : `备选${mi}`}
                                        </span>
                                        <span>{shown.baseId}</span>
                                        {effortTag && (
                                          <span className={cx("rounded px-1 text-[10px] font-sans", mi === 0 ? "bg-canvas/15 opacity-90" : "bg-field text-ink-3")}>
                                            {effortTag}
                                          </span>
                                        )}
                                        {mi > 0 && (
                                          <button
                                            type="button"
                                            onClick={() => promotePrimary(m)}
                                            className="font-sans text-[10px] text-accent-ink hover:underline"
                                            title="设为默认主选模型"
                                          >
                                            设主
                                          </button>
                                        )}
                                        <button
                                          type="button"
                                          aria-label={`移除 ${shown.baseId}`}
                                          onClick={() => updateModels(selectedModels.filter((x) => x !== m))}
                                          className={cx("ml-0.5 leading-none hover:opacity-100", mi === 0 ? "opacity-75" : "text-ink-3 hover:text-ink")}
                                        >
                                          ×
                                        </button>
                                      </span>
                                    );
                                  })}
                                </div>
                              )}

                              {/* Add custom model input + Per-machine selector & Fetch local/gateway models */}
                              <div className="flex flex-wrap items-center gap-2">
                                <input
                                  className={cx(inputCls, "min-w-[180px] flex-1 font-mono")}
                                  placeholder="输入模型 ID 回车添加（支持逗号分隔；留空继承默认）"
                                  value={modelInput[idx] ?? ""}
                                  onChange={(e) => setModelInput((prev) => ({ ...prev, [idx]: e.target.value }))}
                                  onKeyDown={(e) => {
                                    if (e.key === "Enter") {
                                      e.preventDefault();
                                      addCustomModel();
                                    }
                                  }}
                                  spellCheck={false}
                                />
                                <Button
                                  size="sm"
                                  tone="secondary"
                                  icon="plus"
                                  onClick={addCustomModel}
                                  disabled={!rawInput || Boolean(inputProblem)}
                                >
                                  添加
                                </Button>
                                {isLocal && route.cliTool && machineOptions.length > 0 && (
                                  <select
                                    aria-label="选择拉取模型的机器"
                                    data-testid={`pool-route-machine-select-${idx}`}
                                    className={cx(selectCls, "h-9 max-w-[160px] text-[12px]")}
                                    value={activeMachineScope || ALL_MACHINES_SCOPE}
                                    onChange={(e) => {
                                      const nextScope = e.target.value;
                                      setRouteMachineScope((prev) => ({ ...prev, [idx]: nextScope }));
                                      setModelSearch((prev) => ({ ...prev, [idx]: "" }));
                                    }}
                                  >
                                    {machineOptions.map((m) => (
                                      <option key={m.id} value={m.id}>
                                        {m.name}
                                      </option>
                                    ))}
                                    {machineOptions.length > 1 && (
                                      <option value={ALL_MACHINES_SCOPE}>全部在线机器</option>
                                    )}
                                  </select>
                                )}
                                {isLocal && route.cliTool && (
                                  <Button
                                    size="sm"
                                    tone="secondary"
                                    icon="download"
                                    testId={`pool-route-fetch-local-${idx}`}
                                    busy={isFetching}
                                    onClick={() =>
                                      void handleFetchLocalModels(route.cliTool, {
                                        auto: false,
                                        refresh: true,
                                        machineScope: activeMachineScope || ALL_MACHINES_SCOPE,
                                        machines:
                                          activeMachineScope && activeMachineScope !== ALL_MACHINES_SCOPE
                                            ? [activeMachineScope]
                                            : explicitMachines,
                                      })
                                    }
                                  >
                                    拉取模型
                                  </Button>
                                )}
                                {isGateway && route.provider && (
                                  <Button
                                    size="sm"
                                    tone="secondary"
                                    icon="download"
                                    testId={`pool-route-fetch-gateway-${idx}`}
                                    busy={isFetching}
                                    onClick={() => void handleFetchRouteModels(route.provider, { auto: false })}
                                  >
                                    拉取模型
                                  </Button>
                                )}
                              </div>

                              {inputProblem && (
                                <p role="alert" className="text-[11.5px] text-red">
                                  {inputProblem}
                                </p>
                              )}

                              {fetchIssue && (
                                <div
                                  role="alert"
                                  data-testid={`pool-route-fetch-issue-${idx}`}
                                  data-issue-kind={fetchIssue.kind}
                                  className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-hairline bg-field/70 px-2.5 py-1.5 text-[11.5px] text-ink-2"
                                >
                                  <span className="min-w-0 break-words">{formatPoolModelFetchIssue(fetchIssue)}</span>
                                  <button
                                    type="button"
                                    disabled={isFetching}
                                    onClick={() => {
                                      if (isLocal && route.cliTool) {
                                        void handleFetchLocalModels(route.cliTool, {
                                          auto: false,
                                          refresh: true,
                                          machineScope: activeMachineScope || ALL_MACHINES_SCOPE,
                                          machines:
                                            activeMachineScope && activeMachineScope !== ALL_MACHINES_SCOPE
                                              ? [activeMachineScope]
                                              : explicitMachines,
                                        });
                                      } else if (isGateway && route.provider) {
                                        void handleFetchRouteModels(route.provider, { auto: false });
                                      }
                                    }}
                                    className="shrink-0 font-medium text-accent-ink hover:underline disabled:opacity-50"
                                  >
                                    重试
                                  </button>
                                </div>
                              )}

                              {(quickOptions.length + catalogInfo.gatewayOptions.length) > 6 && (
                                <input
                                  className={cx(inputCls, "h-8 text-[12px]")}
                                  placeholder={`筛选模型（原生 ${quickOptions.length} 个${catalogInfo.gatewayOptions.length > 0 ? ` · CLI 网关 ${catalogInfo.gatewayOptions.length} 个` : ""}）…`}
                                  value={modelSearch[idx] ?? ""}
                                  onChange={(e) => setModelSearch((prev) => ({ ...prev, [idx]: e.target.value }))}
                                  spellCheck={false}
                                />
                              )}

                              {/* Multi-select quick model chips: grouped per machine in "all" scope, native vs CLI-gateway separated */}
                              {(() => {
                                const renderOptionButton = (opt: FoldedModelOption, keyPrefix = "") => {
                                  const selIdx = optionSelectedIndex(opt);
                                  const picked = selIdx >= 0;
                                  const eng = inferEngine([opt.id, ...opt.concreteIds]);
                                  return (
                                    <button
                                      key={`${keyPrefix}${opt.id}`}
                                      type="button"
                                      title={opt.label && opt.label !== opt.id ? `${opt.label} (${opt.id})` : opt.id}
                                      onClick={() => toggleOption(opt)}
                                      className={cx(
                                        "inline-flex items-center gap-1.5 rounded-control border px-2.5 py-1 font-mono text-[11.5px] transition-colors",
                                        picked
                                          ? selIdx === 0
                                            ? "border-ink bg-ink text-canvas"
                                            : "border-[var(--accent)] bg-accent-tint text-accent-ink"
                                          : "border-hairline bg-field/60 text-ink-2 hover:text-ink",
                                      )}
                                    >
                                      {eng && <ProviderMark engine={eng} size={12} />}
                                      <span>{opt.id}</span>
                                      {picked && (
                                        <span className="font-sans text-[10px] font-medium opacity-80">
                                          {selIdx === 0 ? "主" : `#${selIdx + 1}`}
                                        </span>
                                      )}
                                    </button>
                                  );
                                };

                                const renderCLIGatewaySection = (
                                  gwOpts: readonly FoldedModelOption[],
                                  sectionKey: string,
                                  testIdSuffix: string,
                                ) => {
                                  const visibleGw = gwOpts.filter(filterOption);
                                  if (gwOpts.length === 0) return null;
                                  const expanded = Boolean(expandedCLIGateways[sectionKey] || (searchQuery && visibleGw.length > 0));
                                  return (
                                    <div
                                      data-testid={`pool-route-cli-gateway-section-${testIdSuffix}`}
                                      className="rounded-control border border-dashed border-hairline bg-field/40 px-2.5 py-2"
                                    >
                                      <button
                                        type="button"
                                        data-testid={`pool-route-cli-gateway-toggle-${testIdSuffix}`}
                                        onClick={() =>
                                          setExpandedCLIGateways((prev) => ({ ...prev, [sectionKey]: !expanded }))
                                        }
                                        className="flex w-full items-center justify-between gap-2 text-left text-[11.5px] text-ink-3 hover:text-ink"
                                      >
                                        <span className="font-medium">
                                          该机器 CLI 配置的网关模型（{gwOpts.length}）
                                        </span>
                                        <span className="text-[11px]">{expanded ? "收起" : "展开查看"}</span>
                                      </button>
                                      {expanded && (
                                        <div className="mt-2 space-y-1.5">
                                          <p className="text-[11px] text-ink-3">
                                            由该机器本地 CLI 中继配置注入，不属于原生登录态目录；默认不作为原生候选，建议优先使用「API 网关」供给。
                                          </p>
                                          <div className="flex max-h-28 flex-wrap gap-1.5 overflow-y-auto">
                                            {visibleGw.map((opt) => renderOptionButton(opt, `gw-${sectionKey}-`))}
                                            {searchQuery && visibleGw.length === 0 && (
                                              <span className="text-[11px] text-ink-3">无匹配的 CLI 网关模型</span>
                                            )}
                                          </div>
                                        </div>
                                      )}
                                    </div>
                                  );
                                };

                                if (isLocal && activeMachineScope === ALL_MACHINES_SCOPE && catalogInfo.machineGroups.length > 0) {
                                  return (
                                    <div className="space-y-2.5" data-testid={`pool-route-machine-groups-${idx}`}>
                                      {catalogInfo.machineGroups.map((group) => {
                                        const visibleNative = group.nativeOptions.filter(filterOption);
                                        const machineLabel =
                                          onlineMachines.find((m) => m.id === group.machineId)?.name || group.machineName;
                                        return (
                                          <div
                                            key={group.machineId}
                                            data-testid={`pool-route-machine-group-${group.machineId}`}
                                            className="space-y-2 rounded-control border border-hairline bg-field/30 p-2.5"
                                          >
                                            <div className="flex flex-wrap items-center justify-between gap-2 text-[11.5px]">
                                              <span className="font-medium text-ink">{machineLabel}</span>
                                              <span className="text-ink-3">
                                                原生模型 {group.nativeOptions.length} 个
                                                {group.gatewayOptions.length > 0
                                                  ? ` · CLI 网关模型 ${group.gatewayOptions.length} 个`
                                                  : ""}
                                              </span>
                                            </div>
                                            <div className="flex max-h-32 flex-wrap gap-1.5 overflow-y-auto">
                                              {visibleNative.map((opt) =>
                                                renderOptionButton(opt, `${group.machineId}-`),
                                              )}
                                              {visibleNative.length === 0 && (
                                                <span className="text-[11px] text-ink-3">
                                                  {searchQuery ? "无匹配的原生模型" : "该机器未返回原生模型"}
                                                </span>
                                              )}
                                            </div>
                                            {renderCLIGatewaySection(
                                              group.gatewayOptions,
                                              `${idx}:${route.cliTool}:${group.machineId}`,
                                              `${idx}-${group.machineId}`,
                                            )}
                                          </div>
                                        );
                                      })}
                                    </div>
                                  );
                                }

                                return (
                                  <div className="space-y-2">
                                    <div className="flex max-h-36 flex-wrap gap-1.5 overflow-y-auto">
                                      {visibleQuickOptions.map((opt) => renderOptionButton(opt))}
                                      {searchQuery && visibleQuickOptions.length === 0 && (
                                        <span className="text-[11.5px] text-ink-3">
                                          没有匹配的模型，可直接在上方输入框回车添加自定义模型 ID。
                                        </span>
                                      )}
                                    </div>
                                    {isLocal &&
                                      renderCLIGatewaySection(
                                        catalogInfo.gatewayOptions,
                                        `${idx}:${route.cliTool}:${activeMachineScope || ALL_MACHINES_SCOPE}`,
                                        `${idx}`,
                                      )}
                                  </div>
                                );
                              })()}
                            </div>
                          );
                        })()}

                        {/* Thinking Effort */}
                        <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
                          <span className="text-[12px] text-ink-3">思考强度</span>
                          <div className="inline-flex flex-wrap rounded-control bg-field p-0.5">
                            {effortChoices.map((ef) => (
                              <button
                                key={ef.id || "auto"}
                                type="button"
                                onClick={() => {
                                  const rewritten = rewriteModelsForEffort(selectedModels, ef.id, allRouteOptions);
                                  patchRoute(idx, {
                                    effort: ef.id,
                                    models: rewritten,
                                    model: rewritten[0] ?? "",
                                  });
                                }}
                                className={cx(
                                  "rounded-control px-2.5 py-1 text-[11.5px] font-medium transition-colors",
                                  route.effort === ef.id
                                    ? "bg-surface text-ink shadow-xs"
                                    : "text-ink-3 hover:text-ink",
                                )}
                              >
                                {ef.label}
                              </button>
                            ))}
                          </div>
                        </div>
                      </div>
                    );
                  })}

                  <Button size="sm" tone="secondary" icon="plus" onClick={addRoute}>
                    添加混合 / 兜底方案
                  </Button>
                </div>
              </div>

              {/* 3. Topology Ready Nodes */}
              {draft.kind === "node" && (
                <div className="grid grid-cols-1 gap-3 border-t border-hairline pt-5 sm:grid-cols-[170px_1fr]">
                  <div>
                    <div className="text-[13px] font-medium text-ink">拓扑就绪节点</div>
                    <p className="mt-0.5 text-[11.5px] leading-relaxed text-ink-3">
                      实时反映当前设备拓扑中满足本池供给的机器；网络域与机器管理请前往「设备拓扑」
                    </p>
                  </div>
                  <div className="flex flex-wrap items-center justify-between gap-2 rounded-card border border-hairline bg-surface/50 px-3.5 py-2.5">
                    <div className="flex flex-wrap items-center gap-1.5 text-[12.5px] text-ink-3">
                      {selectedPool && selectedPool.ready_machines.length > 0 ? (
                        selectedPool.ready_machines.map((mid) => (
                          <span
                            key={mid}
                            className="inline-flex items-center gap-1.5 rounded-full bg-emerald-500/12 px-2.5 py-0.5 text-[12px] font-medium text-emerald-700 dark:text-emerald-300"
                          >
                            <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />
                            {onlineMachines.find((m) => m.id === mid)?.name || mid}
                          </span>
                        ))
                      ) : (
                        <span>
                          {draft.isNew
                            ? "保存后自动匹配设备拓扑中的就绪节点"
                            : "暂未匹配到在线机器（机器接入后自动匹配）"}
                        </span>
                      )}
                    </div>
                    <Button size="sm" tone="secondary" onClick={onOpenTopology}>
                      查看设备拓扑 →
                    </Button>
                  </div>
                </div>
              )}

              {/* 4. Max Concurrent Tasks */}
              <div className="grid grid-cols-1 gap-3 border-t border-hairline pt-5 sm:grid-cols-[170px_1fr]">
                <div>
                  <div className="text-[13px] font-medium text-ink">最大并发任务数</div>
                  <p className="mt-0.5 text-[11.5px] leading-relaxed text-ink-3">
                    达到上限后，新任务自动排队等待空位释放
                  </p>
                </div>
                <div className="inline-flex w-fit rounded-control bg-field p-0.5">
                  {CONCURRENCY_CHOICES.map((n) => (
                    <button
                      key={n}
                      type="button"
                      onClick={() => patchDraft({ maxConcurrent: n })}
                      className={cx(
                        "rounded-control px-3 py-1.5 text-[12px] font-medium transition-colors",
                        draft.maxConcurrent === n
                          ? "bg-surface text-ink shadow-xs"
                          : "text-ink-3 hover:text-ink",
                      )}
                    >
                      {n === 0 ? "不限" : String(n)}
                    </button>
                  ))}
                </div>
              </div>

              {/* 5. Advanced Options */}
              <div className="border-t border-hairline pt-4">
                <button
                  type="button"
                  onClick={() => setShowAdvanced((v) => !v)}
                  className="flex w-full items-center justify-between py-1 text-left text-[13px] font-medium text-ink-2 hover:text-ink"
                >
                  <span>高级选项（备注、别名、池级机器限定、权限与历史回滚）</span>
                  <Icon name={showAdvanced ? "up" : "chevron"} size={14} className={showAdvanced ? "" : "rotate-90"} />
                </button>

                {showAdvanced && (
                  <div className="mt-3 space-y-4 rounded-card border border-hairline bg-surface/50 p-4">
                    <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                      <label className="block space-y-1">
                        <span className="text-[12px] text-ink-2">备注说明</span>
                        <input
                          className={inputCls}
                          placeholder="例如：主力编程池，优先本机登录态"
                          value={draft.description}
                          onChange={(e) => patchDraft({ description: e.target.value })}
                        />
                      </label>
                      <label className="block space-y-1">
                        <span className="text-[12px] text-ink-2">别名（逗号分隔）</span>
                        <input
                          className={cx(inputCls, "font-mono")}
                          placeholder="coding, fast"
                          value={draft.aliasesText}
                          onChange={(e) => patchDraft({ aliasesText: e.target.value })}
                          spellCheck={false}
                        />
                      </label>
                    </div>

                    {draft.kind === "node" && (
                      <div className="space-y-2">
                        <span className="text-[12px] text-ink-2">池级机器限定</span>
                        <div className="flex flex-wrap gap-2">
                          <button
                            type="button"
                            onClick={() => patchDraft({ memberMode: "auto_matching" })}
                            className={cx(
                              "rounded-control border px-3 py-1.5 text-[12px]",
                              draft.memberMode === "auto_matching"
                                ? "border-ink bg-surface text-ink"
                                : "border-hairline text-ink-3",
                            )}
                          >
                            自动匹配所有满足条件的机器
                          </button>
                          <button
                            type="button"
                            onClick={() => patchDraft({ memberMode: "explicit" })}
                            className={cx(
                              "rounded-control border px-3 py-1.5 text-[12px]",
                              draft.memberMode === "explicit"
                                ? "border-ink bg-surface text-ink"
                                : "border-hairline text-ink-3",
                            )}
                          >
                            仅限指定机器
                          </button>
                        </div>

                        {draft.memberMode === "explicit" && (
                          <div className="flex flex-wrap gap-2 pt-1">
                            {onlineMachines.map((m) => {
                              const checked = draft.machines.includes(m.id);
                              return (
                                <button
                                  key={m.id}
                                  type="button"
                                  onClick={() =>
                                    patchDraft({
                                      machines: checked
                                        ? draft.machines.filter((x) => x !== m.id)
                                        : [...draft.machines, m.id],
                                    })
                                  }
                                  className={cx(
                                    "inline-flex items-center gap-1.5 rounded-control border px-2.5 py-1 text-[12px]",
                                    checked
                                      ? "border-ink bg-surface text-ink"
                                      : "border-hairline bg-field/50 text-ink-3",
                                  )}
                                >
                                  <span className={cx("h-1.5 w-1.5 rounded-full", m.online ? "bg-emerald-500" : "bg-ink-3/50")} />
                                  {m.name}
                                </button>
                              );
                            })}
                          </div>
                        )}
                      </div>
                    )}

                    {/* Permission Mode for primary route */}
                    {draft.kind === "node" && draft.routes[0] && (
                      <label className="block space-y-1">
                        <span className="text-[12px] text-ink-2">默认权限模式（主方案）</span>
                        <select
                          className={inputCls}
                          value={draft.routes[0].permissionMode}
                          onChange={(e) => patchRoute(0, { permissionMode: e.target.value })}
                        >
                          {PERMISSION_MODES.map((pm) => (
                            <option key={pm.id || "inherit"} value={pm.id}>
                              {pm.label}
                            </option>
                          ))}
                        </select>
                      </label>
                    )}

                    {/* Topology Zones hint */}
                    {topology && topology.zones.length > 0 && (
                      <div className="text-[11.5px] text-ink-3">
                        当前已配置 {topology.zones.length} 个网络域：{topology.zones.map((z) => z.name || z.id).join("、")}
                      </div>
                    )}

                    {/* Rollback history */}
                    {rollbacks.length > 0 && (
                      <div className="space-y-2 border-t border-hairline pt-3">
                        <div className="flex items-center justify-between">
                          <span className="text-[12px] font-medium text-ink-2">变更历史（可一键回滚）</span>
                          <Button size="sm" tone="quiet" icon="undo" disabled={busy} onClick={() => void handleRollback()}>
                            撤销上次更改
                          </Button>
                        </div>
                        <div className="space-y-1">
                          {rollbacks.slice(0, 6).map((rev) => (
                            <div
                              key={rev.revision}
                              className="flex items-center justify-between rounded-control bg-field/60 px-3 py-1.5 text-[12px]"
                            >
                              <div className="truncate text-ink-2">
                                <span className="font-mono text-ink-3">r{rev.revision}</span> · {rev.action} {rev.pool || ""} ·{" "}
                                <span className="text-ink-3">{ago(rev.at)}</span>
                              </div>
                              <Button size="sm" tone="quiet" disabled={busy} onClick={() => void handleRollback(rev.revision)}>
                                回滚
                              </Button>
                            </div>
                          ))}
                        </div>
                      </div>
                    )}
                  </div>
                )}
              </div>
            </div>
          )}
        </section>
      </div>
    </div>
  );
}
