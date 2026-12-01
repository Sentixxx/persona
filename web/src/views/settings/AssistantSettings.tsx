// Settings › Assistant: tiered assistant profile aligned with Execution Pools & unified Session-Tree projects.
import { Suspense, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { t } from "../../i18n";
import { BASE } from "../../lib/base";
import { integrationHref, integrationScope } from "./integrations-route";
import { SUPERVISE_PURPOSE } from "../../lib/background-supervisor";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { executionCatalog, type ExecutionCatalog } from "../../lib/execution";
import { executionPools, type ExecutionPoolCandidate, type ExecutionPoolView } from "../../lib/execution-pools";
import type { ModelConfigurationBody, ModelProvider, ModelPurpose } from "../../lib/model-config";
import { modelPatch, saveModelPurpose } from "../../lib/model-config-execution";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { useInboxSourcesShown } from "../../lib/subscriptions";
import { mainRuntimeDetails, type MainExecution } from "../../lib/main-runtime";
import { PERMISSION_MODES } from "../../lib/session-actions";
import { ConfigurationManager } from "./ConfigurationManager";
import { AgentAutoNaming, supportsAgentAutoNaming, type AgentAutoNamingState } from "./AgentAutoNaming";
import { aboutMeSaves } from "./about-me-saves";
import { memoryEntries, type MemoryEntry, type MemoryFile } from "../../lib/memory";
import { navigate } from "../../lib/router";
import { momentLabel, upcoming, type Task } from "../../lib/routines";
import { refreshAssistant, useStore } from "../../lib/store";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Group, Pill, Row, settingsInputClass, Switch } from "../settings/SettingsParts";
import { SettingsChapter } from "./SettingsToc";
import { SkillsGroup } from "./Skills";
import { lazyPage } from "../../lib/lazy-page";
import { textareaClass } from "../assistant/parts";
import { MemoryDialog, MemoryRow } from "./AssistantMemory";
import { PersonaAvatar, usePersona } from "../assistant/Persona";
import { TaskTrust } from "./TaskTrust";
import { CacheKeepaliveSettings, type CacheKeepaliveState } from "./CacheKeepaliveSettings";
import { TriageSettings } from "./TriageSettings";
import { PageBoundary } from "../PageBoundary";

const StandingAuthorizations = lazyPage(() => import("./StandingAuthorizations").then((m) => m.StandingAuthorizations));
const OutboundMessages = lazyPage(() => import("./OutboundMessages").then((m) => m.OutboundMessages));
const WorkspaceNaming = lazyPage(() => import("../../ui/WorkspaceNaming").then((m) => m.WorkspaceNamingSettingsGroup));

// ── Execution Pool Binding Helpers ────────────────────────────────────────

interface PoolSlotSpec {
  key: "chat" | "supervise" | "agent" | "triage";
  label: string;
  hint: string;
  purposeIds: readonly string[];
  allowApiPools: boolean;
}

const POOL_SLOTS: readonly PoolSlotSpec[] = [
  { key: "chat", label: "主对话", hint: "与助理日常对话及主会话执行", purposeIds: ["assistant.main", "assistant"], allowApiPools: false },
  { key: "supervise", label: "后台督办", hint: "自动巡检任务进度与交付验收", purposeIds: [SUPERVISE_PURPOSE, "kb"], allowApiPools: true },
  { key: "agent", label: "默认 Agent", hint: "派发编码或研发 Agent 时的默认模型", purposeIds: ["agent.new"], allowApiPools: false },
  { key: "triage", label: "收件箱与飞书分拣", hint: "飞书消息、收件箱分类与轻量代理", purposeIds: ["inbox.triage", "agent.delegate", "lark.agent"], allowApiPools: true },
];

function poolCandidates(pool: ExecutionPoolView): ExecutionPoolCandidate[] {
  if (pool.candidates?.length) return pool.candidates;
  if (pool.spec || pool.launcher) return [{ spec: pool.spec, launcher: pool.launcher }];
  return [];
}

function isNativeChannelId(ch?: string): boolean {
  return Boolean(ch && ch.startsWith("native."));
}

function nativeRuntimeName(ch?: string): string {
  return ch && ch.startsWith("native.") ? ch.slice("native.".length) : "";
}

function resolvePoolTarget(
  pool: ExecutionPoolView,
  purpose: ModelPurpose,
  providers: readonly ModelProvider[],
  execCatalog: ExecutionCatalog | null,
): { providerId: string; model: string; effort: string; permissionMode: string } | null {
  const first = poolCandidates(pool)[0];
  if (!first) return null;
  const ch = first.spec?.channel || "";
  const rt = first.spec?.runtime || nativeRuntimeName(ch) || first.launcher || "";
  const model = first.spec?.model || "";
  const effort = first.spec?.effort || "";
  const permissionMode = first.permission_mode || "";

  if (isNativeChannelId(ch) || (!ch && rt)) {
    const launcherId = `launcher.${rt || "claude"}`;
    const matched = providers.find((p) => p.id === launcherId) ?? providers.find((p) => p.agent === rt);
    if (matched) return { providerId: matched.id, model, effort, permissionMode };
  }
  if (ch) {
    const alias = execCatalog?.aliases?.find(
      (a) => a.spec.channel === ch && (!rt || !a.spec.runtime || a.spec.runtime === rt),
    );
    if (alias) {
      const byAlias = providers.find(
        (p) => p.id === `launcher.${alias.launcher}` || p.id === alias.launcher || p.name === alias.launcher,
      );
      if (byAlias) return { providerId: byAlias.id, model, effort, permissionMode };
    }
    const wantKind = purpose.kind === "api" ? "api" : "launcher";
    const byName =
      providers.find((p) => p.kind === wantKind && (p.id === ch || p.id.endsWith(`.${ch}`) || p.id.includes(ch) || p.name === ch)) ??
      providers.find((p) => p.id === ch || p.id.endsWith(`.${ch}`) || p.name === ch);
    if (byName) return { providerId: byName.id, model, effort, permissionMode };
  }
  if (first.launcher) {
    const byLauncher = providers.find((p) => p.id === `launcher.${first.launcher}` || p.id === first.launcher);
    if (byLauncher) return { providerId: byLauncher.id, model, effort, permissionMode };
  }
  return null;
}

function matchPoolForPurpose(
  purpose: ModelPurpose | undefined,
  pools: readonly ExecutionPoolView[],
  providers: readonly ModelProvider[],
  execCatalog: ExecutionCatalog | null,
): ExecutionPoolView | null {
  if (!purpose) return null;
  const effProvider = purpose.override?.provider || purpose.effective?.provider || "";
  const effModel = purpose.override?.model || purpose.effective?.model || "";
  if (!effProvider && !effModel) return null;
  for (const pool of pools) {
    const target = resolvePoolTarget(pool, purpose, providers, execCatalog);
    if (!target) continue;
    if (target.providerId === effProvider && (!target.model || !effModel || target.model === effModel)) {
      return pool;
    }
  }
  return null;
}

function formatReadableBinding(
  purpose: ModelPurpose | undefined,
  matchedPool: ExecutionPoolView | null,
  providers: readonly ModelProvider[],
): string {
  if (!purpose) return "未绑定（跟随默认）";
  const model = purpose.override?.model || purpose.effective?.model || "";
  if (matchedPool) {
    const poolModel = model || poolCandidates(matchedPool)[0]?.spec?.model || "";
    return [matchedPool.name || matchedPool.id, poolModel].filter(Boolean).join(" · ");
  }
  const rawProvider = purpose.override?.provider || purpose.effective?.provider || "";
  if (!rawProvider || rawProvider.startsWith("legacy.")) {
    return model || "跟随默认";
  }
  const providerObj = providers.find((p) => p.id === rawProvider);
  const label = providerObj?.name || rawProvider.replace(/^launcher\./, "");
  return [label, model].filter(Boolean).join(" · ");
}

function AssistantModelPoolBindings({ manager }: { manager?: string }) {
  const [config, setConfig] = useState<ModelConfigurationBody | null>(null);
  const [pools, setPools] = useState<ExecutionPoolView[]>([]);
  const [execCatalog, setExecCatalog] = useState<ExecutionCatalog | null>(null);
  const [loading, setLoading] = useState(true);
  const [savingKey, setSavingKey] = useState<string | null>(null);

  const loadAll = useCallback(async () => {
    try {
      const [cfg, poolRes, cat] = await Promise.all([
        api<ModelConfigurationBody>("/model-config", manager ? { headers: { [MANAGER_HEADER]: manager } } : undefined).catch(() => null),
        executionPools().catch(() => null),
        executionCatalog().catch(() => null),
      ]);
      setConfig(cfg);
      setPools(poolRes?.pools ?? []);
      setExecCatalog(cat);
    } finally {
      setLoading(false);
    }
  }, [manager]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  const providers = config?.providers ?? [];
  const purposes = config?.purposes ?? [];

  const findPrimaryPurpose = (slot: PoolSlotSpec) =>
    slot.purposeIds.map((id) => purposes.find((p) => p.id === id)).find(Boolean);

  const handleBind = async (slot: PoolSlotSpec, value: string) => {
    const primary = findPrimaryPurpose(slot);
    if (!primary) {
      toast("当前后端未暴露该用途的模型配置", "error");
      return;
    }
    setSavingKey(slot.key);
    try {
      let target: { providerId: string; model: string; effort: string; permissionMode: string } = {
        providerId: "",
        model: "",
        effort: "",
        permissionMode: "",
      };
      if (value.startsWith("pool:")) {
        const poolId = value.slice("pool:".length);
        const pool = pools.find((p) => p.id === poolId);
        if (!pool) return;
        const resolved = resolvePoolTarget(pool, primary, providers, execCatalog);
        if (!resolved) {
          toast(`算力池「${pool.name || pool.id}」尚未匹配到可用的后端提供商，请先在供应商页检查配置`, "error");
          return;
        }
        target = resolved;
      }
      const patch = modelPatch(primary, {
        provider: target.providerId,
        model: target.model,
        effort: target.effort,
        permission_mode: target.permissionMode,
        runtime: primary.override?.runtime || primary.effective?.runtime || "",
        config_dir: primary.override?.config_dir || primary.effective?.config_dir,
      });
      await saveModelPurpose(primary, patch, manager);
      toast(`已更新「${slot.label}」算力池`, "ok");
      await loadAll();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setSavingKey(null);
    }
  };

  return (
    <Group
      anchor="assistant-model-pools"
      title="模型与算力池"
      footer="在此直接为助理各角色绑定算力池；新增能力池或配置 API 网关可前往「算力池」与「供应商」。"
      right={
        <div className="flex items-center gap-1">
          <Button tone="quiet" size="sm" onClick={() => navigate("/pools")}>管理算力池</Button>
          <Button tone="quiet" size="sm" onClick={() => navigate("/providers")}>供应商</Button>
        </div>
      }
    >
      {loading ? (
        <div className="px-4 py-4"><Loading /></div>
      ) : (
        POOL_SLOTS.map((slot) => {
          const purpose = findPrimaryPurpose(slot);
          const matchedPool = matchPoolForPurpose(purpose, pools, providers, execCatalog);
          const allowedPools = pools.filter((p) => (slot.allowApiPools ? true : (p.kind || "node") === "node"));
          const currentValue = matchedPool ? `pool:${matchedPool.id}` : "";
          const summary = formatReadableBinding(purpose, matchedPool, providers);
          return (
            <Row
              key={slot.key}
              label={slot.label}
              hint={`${slot.hint} · 当前：${summary}`}
              wrapHint
              stackOnNarrow
            >
              <select
                aria-label={slot.label}
                value={currentValue}
                disabled={savingKey === slot.key || !purpose}
                onChange={(e) => void handleBind(slot, e.target.value)}
                className="w-full min-w-0 max-w-[240px] rounded-control bg-field px-3 py-2 text-[13px] text-ink shadow-inset-field sm:w-auto [@media(pointer:coarse)]:min-h-11"
              >
                <option value="">{matchedPool ? "重置为跟随默认" : `跟随默认（${summary}）`}</option>
                {allowedPools.map((p) => {
                  const specModel = poolCandidates(p)[0]?.spec?.model;
                  return (
                    <option key={p.id} value={`pool:${p.id}`}>
                      {p.name || p.id}{specModel ? ` · ${specModel}` : ""}
                    </option>
                  );
                })}
              </select>
            </Row>
          );
        })
      )}
    </Group>
  );
}

// ── Collapsible Tier Section ──────────────────────────────────────────────

function TierAccordion({
  title,
  summary,
  defaultOpen = false,
  children,
}: {
  title: string;
  summary: string;
  defaultOpen?: boolean;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(defaultOpen);
  return (
    <div className="mb-4 overflow-hidden rounded-card bg-surface shadow-card">
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-hover"
      >
        <div className="min-w-0 flex-1">
          <div className="text-[13.5px] font-medium text-ink">{title}</div>
          <div className="mt-0.5 truncate text-[11.5px] text-ink-3">{summary}</div>
        </div>
        <Icon
          name="chevronRight"
          size={14}
          className={cx("shrink-0 text-ink-3 transition-transform duration-150", open && "rotate-90")}
        />
      </button>
      {open && <div className="border-t border-line px-3 pt-4 pb-1">{children}</div>}
    </div>
  );
}

// ── Assistant State ───────────────────────────────────────────────────────

interface AssistantState extends AgentAutoNamingState, CacheKeepaliveState {
  manager?: string;
  default_permission_mode?: string;
  readonly_mode?: "sandbox" | "prompt";
  machine_id?: string;
  main?: string;
  main_machine_id?: string;
  launcher?: string;
  cwd?: string;
  timezone?: string;
  notes?: string;
  notes_effective?: string;
  main_tasks_quiet?: boolean;
  approval_mirror_main?: boolean;
  start_requested_tasks?: boolean;
  workspace_naming_version?: string;
  task_workspace_preference?: "prefer-existing" | "prefer-new";
  main_background_folded?: boolean;
  fold_routine_relay_replies?: boolean;
  recent_task_chats?: boolean;
  agent_tasks?: boolean;
  close_ended_terminals?: boolean;
  inbox_signals?: boolean;
  inbox_todo_forward?: boolean;
  integrations_v2?: boolean;
  main_supervises_own_tasks?: boolean;
  auto_supervision_messages?: boolean;
  auto_supervision_mode?: string;
  supervision_triage?: boolean;
  delivery_gate?: string;
  archive_closed_days?: number;
  next_suggestions?: boolean;
  claude_interactive?: boolean;
  owner_reply_approval?: boolean;
  persistent_owner_action_cards?: boolean;
  owner_reply_approval_phrases?: string[];
  idle_close_hours?: number;
  memory_extension_standing_bytes?: number;
  memory_dreaming?: boolean;
}

const MAX_ARCHIVE_DAYS = 3650;
const MAX_IDLE_HOURS = 8760;
const STANDING_MEMORY_BYTES = [4096, 8192, 16384] as const;
const DELIVERY_GATES = ["off", "merged", "live"] as const;
const SUPERVISION_MODES = ["all", "outcomes", "off"] as const;
const LEGACY_SUPERVISION_MODES = ["all", "off"] as const;

function supervisionModeOf(info: Pick<AssistantState, "auto_supervision_mode" | "auto_supervision_messages"> | null | undefined): string | undefined {
  if (typeof info?.auto_supervision_mode === "string") return info.auto_supervision_mode;
  if (typeof info?.auto_supervision_messages === "boolean") return info.auto_supervision_messages ? "all" : "off";
  return undefined;
}

export function AssistantSettings({ bare, manager }: { /** Without its header (the profile page has its own). */ bare?: boolean; manager?: string } = {}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return <ConfigurationManager manager={manager}>{(target) => <AssistantSettingsForManager key={JSON.stringify([target, owner])} manager={target} owner={owner} bare={bare} />}</ConfigurationManager>;
}

function AssistantSettingsForManager({ manager, owner, bare }: { manager: string; owner: string; bare?: boolean }) {
  const [outboundRevision, setOutboundRevision] = useState(0);
  const outboundChanged = useCallback(() => setOutboundRevision((n) => n + 1), []);
  const [notesSaves] = useState(() => aboutMeSaves(manager, owner));
  const scopedApi: typeof api = (path, init) => api(path, { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager } });
  const persona = usePersona();
  const hasInboxSources = useInboxSourcesShown() === true;
  const machines = useStore((s) => s.machines);
  const [info, setInfo] = useState<AssistantState | null>(null);
  const [execution, setExecution] = useState<MainExecution | null>(null);
  const [error, setError] = useState("");
  const [tasks, setTasks] = useState<Task[] | null>(null);
  const [files, setFiles] = useState<MemoryFile[] | null>(null);
  const [memoryError, setMemoryError] = useState("");
  const [open, setOpen] = useState<MemoryEntry | null>(null);

  const [quietBusy, setQuietBusy] = useState(false);
  const [foldBusy, setFoldBusy] = useState(false);
  const [relayBusy, setRelayBusy] = useState(false);
  const [recentBusy, setRecentBusy] = useState(false);
  const [startBusy, setStartBusy] = useState(false);
  const [permissionBusy, setPermissionBusy] = useState(false);
  const [readonlyBusy, setReadonlyBusy] = useState(false);
  const [workspaceBusy, setWorkspaceBusy] = useState(false);
  const [deliveryBusy, setDeliveryBusy] = useState(false);
  const [supervisionBusy, setSupervisionBusy] = useState(false);
  const [supervisionTriageBusy, setSupervisionTriageBusy] = useState(false);
  const [standingBusy, setStandingBusy] = useState(false);
  const [suggestBusy, setSuggestBusy] = useState(false);
  const [interactiveBusy, setInteractiveBusy] = useState(false);
  const [ownerApprovalBusy, setOwnerApprovalBusy] = useState(false);
  const [mirrorBusy, setMirrorBusy] = useState(false);
  const [dreamingBusy, setDreamingBusy] = useState(false);
  const [agentsBusy, setAgentsBusy] = useState(false);

  const setWorkspacePreference = async (value: "prefer-existing" | "prefer-new") => {
    setWorkspaceBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { task_workspace_preference: value } });
      if (r.manager !== manager || r.task_workspace_preference !== value) throw new Error(t("settings-assistantsettings.workspace_unconfirmed"));
      setInfo((i) => (i ? { ...i, task_workspace_preference: r.task_workspace_preference } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setWorkspaceBusy(false); }
  };

  const setPermission = async (mode: string) => {
    setPermissionBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { default_permission_mode: mode } });
      if (r.manager !== manager || r.default_permission_mode !== mode) throw new Error(t("settings-assistantsettings.default_permissions_unconfirmed"));
      setInfo((i) => (i ? { ...i, default_permission_mode: r.default_permission_mode } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setPermissionBusy(false); }
  };

  const setReadonlyMode = async (mode: "sandbox" | "prompt") => {
    setReadonlyBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { readonly_mode: mode } });
      if (r.manager !== manager || r.readonly_mode !== mode) throw new Error(t("settings-assistantsettings.readonly_mode_unconfirmed"));
      setInfo((i) => (i ? { ...i, readonly_mode: r.readonly_mode } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setReadonlyBusy(false); }
  };

  const setDeliveryGate = async (gate: string) => {
    setDeliveryBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { delivery_gate: gate } });
      if (r.manager !== manager || r.delivery_gate !== gate) throw new Error(t("settings-assistantsettings.delivery_gate_unconfirmed"));
      setInfo((i) => (i ? { ...i, delivery_gate: r.delivery_gate } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setDeliveryBusy(false); }
  };

  const supervisionMode = supervisionModeOf(info);
  const supervisionChoices: readonly string[] = typeof info?.auto_supervision_mode === "string" ? SUPERVISION_MODES : LEGACY_SUPERVISION_MODES;
  const setSupervisionMode = async (mode: string) => {
    setSupervisionBusy(true);
    try {
      const body = typeof info?.auto_supervision_mode === "string" ? { auto_supervision_mode: mode } : { auto_supervision_messages: mode !== "off" };
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: body });
      if (r.manager !== manager || supervisionModeOf(r) !== mode) throw new Error(t("settings-assistantsettings.auto_supervision_mode_unconfirmed"));
      setInfo((i) => (i ? { ...i, auto_supervision_mode: r.auto_supervision_mode, auto_supervision_messages: r.auto_supervision_messages } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setSupervisionBusy(false); }
  };

  const setSupervisionTriage = async (on: boolean) => {
    setSupervisionTriageBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { supervision_triage: on } });
      if (r.manager !== manager || r.supervision_triage !== on) throw new Error(t("settings-assistantsettings.supervision_triage_unconfirmed"));
      setInfo((i) => (i ? { ...i, supervision_triage: r.supervision_triage } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setSupervisionTriageBusy(false); }
  };

  const setStandingBytes = async (bytes: number) => {
    setStandingBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { memory_extension_standing_bytes: bytes } });
      if (r.manager !== manager || r.memory_extension_standing_bytes !== bytes) throw new Error(t("settings-assistantsettings.standing_memory_unconfirmed"));
      setInfo((i) => (i ? { ...i, memory_extension_standing_bytes: r.memory_extension_standing_bytes } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setStandingBusy(false); }
  };

  const setSuggestions = async (on: boolean) => {
    setSuggestBusy(true);
    setInfo((i) => (i ? { ...i, next_suggestions: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { next_suggestions: on } });
      setInfo((i) => (i ? { ...i, next_suggestions: r.next_suggestions ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, next_suggestions: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setSuggestBusy(false); }
  };

  const setInteractive = async (on: boolean) => {
    setInteractiveBusy(true);
    setInfo((i) => (i ? { ...i, claude_interactive: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { claude_interactive: on } });
      setInfo((i) => (i ? { ...i, claude_interactive: r.claude_interactive ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, claude_interactive: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setInteractiveBusy(false); }
  };

  const setOwnerApproval = async (field: "owner_reply_approval" | "persistent_owner_action_cards", on: boolean) => {
    const before = info;
    setOwnerApprovalBusy(true);
    setInfo((i) => (i ? { ...i, [field]: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { [field]: on } });
      if (r.manager !== manager || r[field] !== on) throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      setInfo((i) => (i ? { ...i, [field]: r[field] } : i));
    } catch (e) {
      setInfo((i) => (i && before ? { ...i, [field]: before[field] } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setOwnerApprovalBusy(false); }
  };

  const setOwnerApprovalPhrases = async (phrases: string[]) => {
    setOwnerApprovalBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { owner_reply_approval_phrases: phrases } });
      if (r.manager !== manager || JSON.stringify(r.owner_reply_approval_phrases) !== JSON.stringify(phrases)) {
        throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      }
      setInfo((i) => (i ? { ...i, owner_reply_approval_phrases: r.owner_reply_approval_phrases } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      throw e;
    } finally { setOwnerApprovalBusy(false); }
  };

  const setFolded = async (on: boolean) => {
    setFoldBusy(true);
    setInfo((i) => (i ? { ...i, main_background_folded: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { main_background_folded: on } });
      setInfo((i) => (i ? { ...i, main_background_folded: r.main_background_folded ?? on } : i));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      setInfo((i) => (i ? { ...i, main_background_folded: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setFoldBusy(false); }
  };

  const setRelayReplies = async (on: boolean) => {
    setRelayBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { fold_routine_relay_replies: on } });
      if (r.manager !== manager || r.fold_routine_relay_replies !== on) throw new Error(t("settings-assistantsettings.relay_unconfirmed"));
      setInfo((i) => (i ? { ...i, fold_routine_relay_replies: on } : i));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setRelayBusy(false); }
  };

  const setRecentTaskChats = async (on: boolean) => {
    setRecentBusy(true);
    setInfo((i) => (i ? { ...i, recent_task_chats: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { recent_task_chats: on } });
      setInfo((i) => (i ? { ...i, recent_task_chats: r.recent_task_chats ?? on } : i));
      void refreshAssistant().catch(() => {});
    } catch (e) {
      setInfo((i) => (i ? { ...i, recent_task_chats: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setRecentBusy(false); }
  };

  const setQuiet = async (on: boolean) => {
    setQuietBusy(true);
    setInfo((i) => (i ? { ...i, main_tasks_quiet: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { main_tasks_quiet: on } });
      setInfo((i) => (i ? { ...i, main_tasks_quiet: r.main_tasks_quiet ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, main_tasks_quiet: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setQuietBusy(false); }
  };

  const setApprovalMirror = async (on: boolean) => {
    setMirrorBusy(true);
    setInfo((i) => (i ? { ...i, approval_mirror_main: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { approval_mirror_main: on } });
      setInfo((i) => (i ? { ...i, approval_mirror_main: r.approval_mirror_main ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, approval_mirror_main: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setMirrorBusy(false); }
  };

  const setMemoryDreaming = async (on: boolean) => {
    const before = info?.memory_dreaming;
    setDreamingBusy(true);
    setInfo((i) => (i ? { ...i, memory_dreaming: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { memory_dreaming: on } });
      if (r.manager !== manager || r.memory_dreaming !== on) throw new Error(t("settings-assistantsettings.memory_dreaming_unconfirmed"));
      setInfo((i) => (i ? { ...i, memory_dreaming: r.memory_dreaming } : i));
    } catch (e) {
      setInfo((i) => (i && typeof before === "boolean" ? { ...i, memory_dreaming: before } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setDreamingBusy(false); }
  };

  const setAgents = async (patch: { agent_tasks: boolean } | { close_ended_terminals: boolean } | { inbox_signals: boolean } | { inbox_todo_forward: boolean } | { main_supervises_own_tasks: boolean } | { archive_closed_days: number } | { idle_close_hours: number }) => {
    const before = info;
    setAgentsBusy(true);
    setInfo((i) => (i ? { ...i, ...patch } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      setInfo((i) => (i ? {
        ...i,
        agent_tasks: r.agent_tasks ?? i.agent_tasks,
        close_ended_terminals: r.close_ended_terminals ?? i.close_ended_terminals,
        inbox_signals: r.inbox_signals ?? i.inbox_signals,
        inbox_todo_forward: r.inbox_todo_forward ?? i.inbox_todo_forward,
        main_supervises_own_tasks: r.main_supervises_own_tasks ?? i.main_supervises_own_tasks,
        archive_closed_days: r.archive_closed_days ?? i.archive_closed_days,
        idle_close_hours: r.idle_close_hours ?? i.idle_close_hours,
      } : i));
    } catch (e) {
      setInfo((i) => (i && before ? {
        ...i,
        agent_tasks: before.agent_tasks,
        close_ended_terminals: before.close_ended_terminals,
        inbox_signals: before.inbox_signals,
        inbox_todo_forward: before.inbox_todo_forward,
        main_supervises_own_tasks: before.main_supervises_own_tasks,
        archive_closed_days: before.archive_closed_days,
        idle_close_hours: before.idle_close_hours,
      } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setAgentsBusy(false); }
  };

  const setStartRequested = async (on: boolean) => {
    setStartBusy(true);
    setInfo((i) => (i ? { ...i, start_requested_tasks: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { start_requested_tasks: on } });
      setInfo((i) => (i ? { ...i, start_requested_tasks: r.start_requested_tasks ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, start_requested_tasks: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setStartBusy(false); }
  };

  const loadMemory = async () => {
    try {
      const r = await scopedApi<{ files: MemoryFile[] }>("/assistant/memory?view=cards");
      setFiles(r.files ?? []);
      setMemoryError("");
    } catch (e) {
      setMemoryError(errorText(e));
      setFiles((f) => f ?? []);
    }
  };

  const load = () => {
    setError("");
    scopedApi<AssistantState>("/assistant").then((r) => setInfo(r), (e) => setError(errorText(e)));
    scopedApi<MainExecution>("/assistant?view=main-runtime").then(setExecution, () => setExecution(null));
    scopedApi<{ tasks: Task[] }>("/assistant/tasks").then((r) => setTasks(r.tasks ?? []), () => setTasks([]));
    void loadMemory();
  };
  useEffect(load, []);

  const machine = machines.find((m) => m.id === info?.machine_id);
  const machineName = machine?.name || info?.machine_id || "";
  const routed = info?.main_machine_id && execution?.machine_id && execution.machine_id !== info.main_machine_id;
  const runtime = routed ? {} : mainRuntimeDetails(info?.main, execution ?? undefined);
  const entries = useMemo(() => memoryEntries(files ?? []), [files]);
  const on = tasks?.filter((task) => task.enabled).length ?? 0;
  const next = tasks ? upcoming(tasks, 1)[0] : undefined;
  const deduplicateInboxForward = info?.integrations_v2 === true && hasInboxSources;
  const inboxForwardSourcesHref = `${integrationHref({ scope: integrationScope(manager), view: { kind: "data-flow", tab: "rules" }, filter: "all" })}#inbox-todo-forward`;

  if (!info && !error) return <Loading />;

  return (
    <>
      {!bare && (
        <div className="mb-6 flex items-center gap-3 px-1">
          <PersonaAvatar
            size={44}
            fallback={
              <span className="flex size-11 shrink-0 items-center justify-center rounded-full bg-ink text-surface">
                <Icon name="spark" size={18} />
              </span>
            }
          />
          <div className="min-w-0 flex-1">
            <div className="text-[15px] font-semibold text-ink">{persona.name}</div>
            <div className="truncate text-[12px] text-ink-3">{machineName ? t("settings-assistantsettings.subtitle_on", { machine: machineName }) : t("settings-assistantsettings.subtitle")}</div>
          </div>
          {machine && <Pill tone={machine.online ? "green" : undefined}>{machine.online ? t("settings-assistantsettings.online") : t("settings-assistantsettings.offline")}</Pill>}
        </div>
      )}

      {error && (
        <div className="mb-4 flex items-center gap-3">
          <p role="alert" className="min-w-0 flex-1 text-[13px] break-words text-red">{error}</p>
          <Button icon="retry" onClick={load}>{t("settings-assistantsettings.retry")}</Button>
        </div>
      )}

      {/* ── L1 · 核心：模型与算力池 ────────────────────────────────────── */}
      <SettingsChapter id="models-pools" title="模型与算力池">
        <AssistantModelPoolBindings manager={manager} />
      </SettingsChapter>

      {/* ── L1 · 核心：人格、记忆与技能 ────────────────────────────────── */}
      <SettingsChapter id="memory-skills" title="人格与记忆">
        <Group anchor="knows" title={t("settings-assistantsettings.knows_title")} footer={t("settings-assistantsettings.knows_footer")}>
          {info && <AboutMe notesSaves={notesSaves} info={info} onSaved={(notes) => setInfo((i) => (i ? { ...i, notes, notes_effective: notes.trim() } : i))} />}
          <div className="flex items-center gap-2 px-4 pt-3 pb-1.5">
            <span className="flex-1 text-[13px] font-medium text-ink">{t("settings-assistantsettings.memory")}</span>
            {files && entries.length > 0 && <span className="text-[11.5px] text-ink-3 tabular-nums">{t("settings-assistantsettings.memory_count", { count: entries.length })}</span>}
          </div>
          {files === null ? (
            <div className="px-4 py-4"><Loading /></div>
          ) : entries.length === 0 ? (
            <p className="px-4 py-4 text-[12.5px] leading-relaxed text-ink-3">{memoryError ? t("settings-assistantsettings.memory_load_failed", { error: memoryError }) : t("settings-assistantsettings.memory_empty")}</p>
          ) : (
            entries.map((e) => <MemoryRow key={e.file.name} e={e} onOpen={() => setOpen(e)} />)
          )}
        </Group>

        <SkillsGroup manager={manager} />

        <Group title="项目目录与说明" footer="项目仓库、跨机器目录绑定、默认算力池与项目指令现已统一在「项目会话树」内管理。">
          <Row
            label="管理项目目录、仓库与说明"
            hint="在项目会话树的「目录与配置」标签中维护"
            onClick={() => navigate("/session-tree")}
          >
            <span className="text-[12px] text-ink-3">前往会话树</span>
          </Row>
        </Group>
      </SettingsChapter>

      {/* ── L2 · 工作流：主动督办与任务 ────────────────────────────────── */}
      <SettingsChapter id="supervision" title="督办与任务">
        <Group title="定时与督办" footer="配置助理定时巡检、自动督办任务及收件箱流转规则。">
          <Row
            anchor="routines"
            label={t("settings-assistantsettings.routines")}
            hint={tasks === null ? undefined : next ? t("settings-assistantsettings.next_task", { when: momentLabel(next.at, new Date()), title: next.title }) : t("settings-assistantsettings.nothing_scheduled")}
            onClick={() => navigate({ name: "routines" })}
          >
            {tasks !== null && <span>{on === 0 ? t("settings-assistantsettings.routines_off") : t("settings-assistantsettings.routines_on", { count: on })}</span>}
          </Row>
          <Row label={t("settings-assistantsettings.start_requested")} hint={t("settings-assistantsettings.start_footer")} wrapHint anchor="start-requested">
            <Switch on={info?.start_requested_tasks ?? true} onChange={(v) => void setStartRequested(v)} disabled={!info || startBusy} label={t("settings-assistantsettings.start_requested")} />
          </Row>
          {supervisionMode !== undefined && info && (
            <Row label={t("settings-assistantsettings.auto_supervision_mode")} hint={t("settings-assistantsettings.auto_supervision_mode_hint")} wrapHint stackOnNarrow anchor="auto-supervision-mode">
              <select
                aria-label={t("settings-assistantsettings.auto_supervision_mode")}
                value={supervisionMode}
                disabled={info.manager !== manager || supervisionBusy}
                className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field pointer-coarse:min-h-11"
                onChange={(e) => void setSupervisionMode(e.target.value)}
              >
                {!supervisionChoices.includes(supervisionMode) && <option value={supervisionMode} disabled>{supervisionMode}</option>}
                {supervisionChoices.map((m) => <option key={m} value={m}>{t(`settings-assistantsettings.auto_supervision_mode_${m}`)}</option>)}
              </select>
            </Row>
          )}
          {typeof info?.main_supervises_own_tasks === "boolean" && (
            <Row label={t("settings-assistantsettings.main_supervises")} hint={t("settings-assistantsettings.main_supervises_hint")} wrapHint>
              <Switch on={info.main_supervises_own_tasks} onChange={(v) => void setAgents({ main_supervises_own_tasks: v })} disabled={agentsBusy} label={t("settings-assistantsettings.main_supervises")} />
            </Row>
          )}
          {typeof info?.delivery_gate === "string" && (
            <Row label={t("settings-assistantsettings.delivery_gate")} hint={t("settings-assistantsettings.delivery_gate_hint")} wrapHint stackOnNarrow anchor="delivery-gate">
              <select
                aria-label={t("settings-assistantsettings.delivery_gate")}
                value={info.delivery_gate}
                disabled={info.manager !== manager || deliveryBusy}
                className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field pointer-coarse:min-h-11"
                onChange={(e) => void setDeliveryGate(e.target.value)}
              >
                {!(DELIVERY_GATES as readonly string[]).includes(info.delivery_gate) && <option value={info.delivery_gate} disabled>{info.delivery_gate}</option>}
                {DELIVERY_GATES.map((gate) => <option key={gate} value={gate}>{t(`settings-assistantsettings.delivery_gate_${gate}`)}</option>)}
              </select>
            </Row>
          )}
          {typeof info?.inbox_todo_forward === "boolean" && (
            deduplicateInboxForward ? (
              <a
                data-settings-row="inbox-todo-forward"
                href={BASE + inboxForwardSourcesHref}
                onClick={(e) => {
                  if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
                  e.preventDefault();
                  navigate(inboxForwardSourcesHref);
                }}
                className="flex items-center justify-between gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
              >
                <div className="min-w-0 flex-1">
                  <div className="truncate text-meta text-ink">{t("settings-assistantsettings.inbox_todo_forward")}</div>
                  <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-assistantsettings.inbox_todo_forward_moved_hint")}</div>
                </div>
                <div className="flex shrink-0 items-center gap-2 text-label text-ink-2">
                  <span>{t(info.inbox_todo_forward ? "settings-assistantsettings.inbox_todo_forward_on" : "settings-assistantsettings.inbox_todo_forward_off")}</span>
                  <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
                </div>
              </a>
            ) : (
              <Row anchor="inbox-todo-forward" label={t("settings-assistantsettings.inbox_todo_forward")} hint={t("settings-assistantsettings.inbox_todo_forward_hint")} wrapHint>
                <Switch on={info.inbox_todo_forward} onChange={(v) => void setAgents({ inbox_todo_forward: v })} disabled={agentsBusy} label={t("settings-assistantsettings.inbox_todo_forward")} />
              </Row>
            )
          )}
          <Row label={t("settings-assistantsettings.quiet_tasks")} anchor="quiet-tasks">
            <Switch on={info?.main_tasks_quiet ?? true} onChange={(v) => void setQuiet(v)} disabled={!info || quietBusy} label={t("settings-assistantsettings.quiet_tasks")} />
          </Row>
          <Row label={t("settings-assistantsettings.background_folded")} anchor="background-folded">
            <Switch on={info?.main_background_folded ?? true} onChange={(v) => void setFolded(v)} disabled={!info || foldBusy} label={t("settings-assistantsettings.background_folded")} />
          </Row>
        </Group>
      </SettingsChapter>

      {/* ── L2 · 安全：权限与对外授权 ──────────────────────────────────── */}
      <SettingsChapter id="security" title="权限与授权">
        <Group title={t("settings-assistantsettings.default_permissions")} footer={t("settings-assistantsettings.default_permissions_hint")}>
          <Row label={t("settings-assistantsettings.default_permissions")} anchor="default-permissions">
            <select
              aria-label={t("settings-assistantsettings.default_permissions")}
              value={info?.default_permission_mode ?? ""}
              disabled={!info || info.manager !== manager || permissionBusy}
              className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-[13px] text-ink shadow-inset-field"
              onChange={(e) => void setPermission(e.target.value)}
            >
              <option value="" disabled>{t("settings-assistantsettings.default_permissions_unset")}</option>
              {PERMISSION_MODES.map((mode) => <option key={mode.id} value={mode.id}>{mode.title}</option>)}
            </select>
          </Row>
          <Row label={t("settings-assistantsettings.readonly_mode")} hint={t("settings-assistantsettings.readonly_mode_hint")} wrapHint stackOnNarrow anchor="readonly-mode">
            <select
              aria-label={t("settings-assistantsettings.readonly_mode")}
              value={info?.readonly_mode ?? "sandbox"}
              disabled={!info || info.manager !== manager || readonlyBusy}
              className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field pointer-coarse:min-h-11"
              onChange={(e) => void setReadonlyMode(e.target.value as "sandbox" | "prompt")}
            >
              <option value="sandbox">{t("settings-assistantsettings.readonly_mode_sandbox")}</option>
              <option value="prompt">{t("settings-assistantsettings.readonly_mode_prompt")}</option>
            </select>
          </Row>
          {typeof info?.approval_mirror_main === "boolean" && (
            <Row label={t("settings-assistantsettings.approval_mirror_main")} hint={t("settings-assistantsettings.approval_mirror_main_hint")} wrapHint stackOnNarrow anchor="approval-mirror-main">
              <Switch on={info.approval_mirror_main} onChange={(v) => void setApprovalMirror(v)} disabled={mirrorBusy || info.manager !== manager} label={t("settings-assistantsettings.approval_mirror_main")} />
            </Row>
          )}
        </Group>

        <PageBoundary page="outbound-messages">
          <Suspense fallback={<Loading />}>
            <OutboundMessages manager={manager} changed={outboundChanged} />
          </Suspense>
        </PageBoundary>

        <PageBoundary page="standing-authorizations">
          <Suspense fallback={<Group anchor="standing-authorizations" title={t("settings-standing.title")}><Loading /></Group>}>
            <StandingAuthorizations key={outboundRevision} manager={manager} />
          </Suspense>
        </PageBoundary>

        {typeof info?.owner_reply_approval === "boolean" && typeof info.persistent_owner_action_cards === "boolean" && Array.isArray(info.owner_reply_approval_phrases) && (
          <TierAccordion
            title={t("settings-assistantsettings.owner_approval_title")}
            summary={info.owner_reply_approval ? "已开启机主口令回复审批" : "默认关闭 · 点击配置口令审批与动作卡片留存"}
            defaultOpen={info.owner_reply_approval}
          >
            <Group anchor="owner-reply-approval" footer={t("settings-assistantsettings.owner_approval_footer")}>
              <Row label={t("settings-assistantsettings.owner_approval_switch")} hint={t("settings-assistantsettings.owner_approval_switch_hint")} wrapHint>
                <Switch on={info.owner_reply_approval} onChange={(v) => void setOwnerApproval("owner_reply_approval", v)} disabled={ownerApprovalBusy} label={t("settings-assistantsettings.owner_approval_switch")} />
              </Row>
              <Row label={t("settings-assistantsettings.owner_approval_persistent")} hint={t("settings-assistantsettings.owner_approval_persistent_hint")} wrapHint>
                <Switch on={info.persistent_owner_action_cards} onChange={(v) => void setOwnerApproval("persistent_owner_action_cards", v)} disabled={ownerApprovalBusy} label={t("settings-assistantsettings.owner_approval_persistent")} />
              </Row>
              <OwnerApprovalPhrasesField value={info.owner_reply_approval_phrases} disabled={ownerApprovalBusy} onSave={setOwnerApprovalPhrases} />
            </Group>
          </TierAccordion>
        )}
      </SettingsChapter>

      {/* ── L3 · 高级设置（全部默认折叠）────────────────────────────────── */}
      <SettingsChapter id="advanced" title="高级设置">
        <TierAccordion
          title="会话分拣与自动续跑"
          summary="Agent 停止后的自动判别、自动继续、定时唤醒与未回复提醒"
        >
          <TriageSettings onModel={() => navigate("/pools")} />
        </TierAccordion>

        <TierAccordion
          title="工作区与 Agent 运行细节"
          summary="工作区偏好、可信目录、自动命名、空闲关闭与归档周期"
        >
          <Group title="工作区与信任">
            <Row label={t("settings-assistantsettings.workspace_preference")} hint={t("settings-assistantsettings.workspace_hint")} wrapHint stackOnNarrow anchor="workspace-preference">
              <select
                aria-label={t("settings-assistantsettings.workspace_preference")}
                value={info?.task_workspace_preference ?? "prefer-existing"}
                disabled={!info || info.manager !== manager || workspaceBusy}
                className="w-full min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-[13px] text-ink shadow-inset-field sm:w-auto [@media(pointer:coarse)]:min-h-11"
                onChange={(e) => void setWorkspacePreference(e.target.value as "prefer-existing" | "prefer-new")}
              >
                <option value="prefer-existing">{t("settings-assistantsettings.workspace_prefer_existing")}</option>
                <option value="prefer-new">{t("settings-assistantsettings.workspace_prefer_new")}</option>
              </select>
            </Row>
            <TaskTrust manager={manager} machineName={(id) => machines.find((m) => m.id === id)?.name || id} />
          </Group>

          {info?.manager === manager && info.workspace_naming_version && (
            <div data-settings-group="workspace-naming">
              <PageBoundary page="workspace-naming">
                <Suspense fallback={<Loading />}>
                  <WorkspaceNaming manager={manager} owner={owner} version={info.workspace_naming_version} />
                </Suspense>
              </PageBoundary>
            </div>
          )}

          {info && (
            <Group anchor="agents" title="Agent 生命周期与信号">
              {supportsAgentAutoNaming(info) && (
                <AgentAutoNaming
                  info={info}
                  manager={manager}
                  owner={owner}
                  onSaved={(patch) => setInfo((current) => (current ? { ...current, ...patch } : current))}
                />
              )}
              {typeof info.supervision_triage === "boolean" && (
                <Row label={t("settings-assistantsettings.supervision_triage")} hint={t("settings-assistantsettings.supervision_triage_hint")} wrapHint anchor="supervision-triage">
                  <Switch on={info.supervision_triage} onChange={(v) => void setSupervisionTriage(v)} disabled={info.manager !== manager || supervisionTriageBusy} label={t("settings-assistantsettings.supervision_triage")} />
                </Row>
              )}
              {typeof info.agent_tasks === "boolean" && (
                <Row label={t("settings-assistantsettings.agent_tasks")} hint={t("settings-assistantsettings.agent_tasks_hint")} wrapHint>
                  <Switch on={info.agent_tasks} onChange={(v) => void setAgents({ agent_tasks: v })} disabled={agentsBusy} label={t("settings-assistantsettings.agent_tasks")} />
                </Row>
              )}
              {typeof info.close_ended_terminals === "boolean" && (
                <Row label={t("settings-assistantsettings.close_ended_terminals")} hint={t("settings-assistantsettings.close_ended_terminals_hint")} wrapHint>
                  <Switch on={info.close_ended_terminals} onChange={(v) => void setAgents({ close_ended_terminals: v })} disabled={agentsBusy} label={t("settings-assistantsettings.close_ended_terminals")} />
                </Row>
              )}
              {typeof info.inbox_signals === "boolean" && (
                <Row label={t("settings-assistantsettings.inbox_signals")} hint={t("settings-assistantsettings.inbox_signals_hint")} wrapHint>
                  <Switch on={info.inbox_signals} onChange={(v) => void setAgents({ inbox_signals: v })} disabled={agentsBusy} label={t("settings-assistantsettings.inbox_signals")} />
                </Row>
              )}
              {typeof info.idle_close_hours === "number" && (
                <Row label={t("settings-assistantsettings.idle_close")} hint={t("settings-assistantsettings.idle_close_hint")} wrapHint>
                  <DaysField value={info.idle_close_hours} max={MAX_IDLE_HOURS} disabled={agentsBusy} label={t("settings-assistantsettings.idle_close")} onCommit={(hours) => void setAgents({ idle_close_hours: hours })} />
                  <span className="whitespace-nowrap">{t("settings-assistantsettings.idle_close_unit")}</span>
                </Row>
              )}
              {typeof info.archive_closed_days === "number" && (
                <Row label={t("settings-assistantsettings.archive_closed")} hint={t("settings-assistantsettings.archive_closed_hint")} wrapHint>
                  <DaysField value={info.archive_closed_days} disabled={agentsBusy} label={t("settings-assistantsettings.archive_closed")} onCommit={(days) => void setAgents({ archive_closed_days: days })} />
                  <span className="whitespace-nowrap">{t("settings-assistantsettings.archive_closed_unit")}</span>
                </Row>
              )}
            </Group>
          )}
        </TierAccordion>

        <TierAccordion
          title="对话展示与记忆微调"
          summary="定时任务对话展示、下一条建议、记忆整理与常驻记忆预算"
        >
          <Group title="对话展示">
            {typeof info?.fold_routine_relay_replies === "boolean" && (
              <Row label={t("settings-assistantsettings.relay_replies")} hint={t("settings-assistantsettings.relay_replies_footer")} wrapHint anchor="relay-replies">
                <Switch on={info.fold_routine_relay_replies} onChange={(v) => void setRelayReplies(v)} disabled={relayBusy} label={t("settings-assistantsettings.relay_replies")} />
              </Row>
            )}
            {typeof info?.recent_task_chats === "boolean" && (
              <Row label={t("settings-assistantsettings.recent_task_chats")} hint={t("settings-assistantsettings.recent_task_chats_footer")} wrapHint anchor="recent-task-chats">
                <Switch on={info.recent_task_chats} onChange={(v) => void setRecentTaskChats(v)} disabled={recentBusy} label={t("settings-assistantsettings.recent_task_chats")} />
              </Row>
            )}
            {typeof info?.next_suggestions === "boolean" && (
              <Row label={t("settings-assistantsettings.next_suggestions")} hint={t("settings-assistantsettings.next_suggestions_footer")} wrapHint anchor="next-suggestions">
                <Switch on={info.next_suggestions} onChange={(v) => void setSuggestions(v)} disabled={suggestBusy} label={t("settings-assistantsettings.next_suggestions")} />
              </Row>
            )}
          </Group>

          <Group title="记忆微调">
            {typeof info?.memory_dreaming === "boolean" && (
              <Row label={t("settings-assistantsettings.memory_dreaming")} hint={t("settings-assistantsettings.memory_dreaming_hint")} wrapHint anchor="memory-dreaming">
                <Switch
                  on={info.memory_dreaming}
                  onChange={(v) => void setMemoryDreaming(v)}
                  disabled={dreamingBusy || info.manager !== manager}
                  label={t("settings-assistantsettings.memory_dreaming")}
                />
              </Row>
            )}
            {typeof info?.memory_extension_standing_bytes === "number" && (
              <Row label={t("settings-assistantsettings.standing_memory")} hint={t("settings-assistantsettings.standing_memory_hint")} wrapHint anchor="standing-memory">
                <select
                  aria-label={t("settings-assistantsettings.standing_memory")}
                  value={String(info.memory_extension_standing_bytes)}
                  disabled={info.manager !== manager || standingBusy}
                  className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field"
                  onChange={(e) => void setStandingBytes(Number(e.target.value))}
                >
                  {!(STANDING_MEMORY_BYTES as readonly number[]).includes(info.memory_extension_standing_bytes) && (
                    <option value={String(info.memory_extension_standing_bytes)} disabled>{info.memory_extension_standing_bytes}</option>
                  )}
                  {STANDING_MEMORY_BYTES.map((bytes) => (
                    <option key={bytes} value={String(bytes)}>{t(`settings-assistantsettings.standing_memory_${bytes / 1024}kb`)}</option>
                  ))}
                </select>
              </Row>
            )}
          </Group>
        </TierAccordion>

        <TierAccordion
          title="运行环境与性能"
          summary={`${machineName || "未指定机器"} · ${info?.timezone || "默认时区"} · 缓存保活与 CLI 模式`}
        >
          <Group
            anchor="runs-on"
            title={t("settings-assistantsettings.runs_on_title")}
            footer={machineName ? t("settings-assistantsettings.runs_on_footer", { machine: machineName }) : t("settings-assistantsettings.runs_on_none")}
            right={<Button tone="quiet" size="sm" onClick={() => navigate("/topology")}>机器拓扑</Button>}
          >
            <Row label={t("settings-assistantsettings.machine")} anchor="runs-on-machine">
              <span className="max-w-[220px] truncate">{machineName || t("settings-assistantsettings.machine_none")}</span>
            </Row>
            {runtime.place && (
              <Row label={t("settings-assistantsettings.main_place")}>
                <span data-main-runtime-place className="max-w-[220px] truncate" title={runtime.place}>{runtime.place}</span>
              </Row>
            )}
            {runtime.runtime && (
              <Row label={t("settings-assistantsettings.main_runtime")} hint={runtime.note} wrapHint>
                <span data-main-runtime-tool className="max-w-[220px] truncate" title={runtime.runtime}>{runtime.runtime}</span>
              </Row>
            )}
            <Row label={t("settings-assistantsettings.cwd")} mono anchor="runs-on-cwd">
              <span className="max-w-[300px] truncate" title={info?.cwd}>{info?.cwd || "~/.persona/assistant"}</span>
            </Row>
            {info?.timezone && <Row label={t("settings-assistantsettings.timezone")}>{info.timezone}</Row>}
          </Group>

          {info && (
            <CacheKeepaliveSettings
              value={info}
              save={async (patch) => {
                const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
                if (r.manager !== manager || Object.entries(patch).some(([key, v]) => r[key as keyof CacheKeepaliveState] !== v)) {
                  throw new Error(t("settings-cachekeepalive.unconfirmed"));
                }
                setInfo((current) => (current ? {
                  ...current,
                  cache_keepalive: r.cache_keepalive,
                  cache_keepalive_minutes: r.cache_keepalive_minutes,
                  cache_keepalive_max: r.cache_keepalive_max,
                } : current));
              }}
            />
          )}

          {typeof info?.claude_interactive === "boolean" && (
            <Group anchor="claude-interactive" footer={t("settings-assistantsettings.claude_interactive_footer")}>
              <Row label={t("settings-assistantsettings.claude_interactive")}>
                <Switch on={info.claude_interactive} onChange={(v) => void setInteractive(v)} disabled={interactiveBusy} label={t("settings-assistantsettings.claude_interactive")} />
              </Row>
            </Group>
          )}
        </TierAccordion>
      </SettingsChapter>

      {open && (
        <MemoryDialog
          scopedApi={scopedApi}
          key={open.file.name}
          entry={open}
          onClose={() => setOpen(null)}
          onChanged={() => void loadMemory()}
        />
      )}
    </>
  );
}

// ── Field Helpers ─────────────────────────────────────────────────────────

function OwnerApprovalPhrasesField({ value, disabled, onSave }: { value: string[]; disabled: boolean; onSave: (phrases: string[]) => Promise<void> }) {
  const [draft, setDraft] = useState(value.join("\n"));
  const [saving, setSaving] = useState(false);
  useEffect(() => { if (!saving) setDraft(value.join("\n")); }, [value, saving]);
  const phrases = draft.split("\n").map((phrase) => phrase.trim()).filter(Boolean);
  const changed = JSON.stringify(phrases) !== JSON.stringify(value);
  const save = async () => {
    setSaving(true);
    try { await onSave(phrases); } catch { /* handled by parent */ } finally { setSaving(false); }
  };
  return (
    <div className="px-4 py-3">
      <label className="mb-2 block text-meta font-medium text-ink" htmlFor="owner-approval-phrases">{t("settings-assistantsettings.owner_approval_phrases")}</label>
      <textarea
        id="owner-approval-phrases"
        aria-label={t("settings-assistantsettings.owner_approval_phrases")}
        className={cx(textareaClass, "min-h-24 font-mono")}
        value={draft}
        disabled={disabled || saving}
        onChange={(e) => setDraft(e.target.value)}
      />
      <div className="mt-2 flex items-center gap-3">
        <p className="min-w-0 flex-1 text-label leading-relaxed text-ink-3">{t("settings-assistantsettings.owner_approval_phrases_hint")}</p>
        <Button disabled={disabled || saving || !changed || phrases.length === 0} onClick={() => void save()}>{t("settings-assistantsettings.owner_approval_save_phrases")}</Button>
      </div>
    </div>
  );
}

function DaysField({ value, max = MAX_ARCHIVE_DAYS, disabled, label, onCommit }: { value: number; max?: number; disabled?: boolean; label: string; onCommit: (days: number) => void }) {
  const [draft, setDraft] = useState(String(value));
  const [was, setWas] = useState(value);
  if (was !== value) {
    setWas(value);
    setDraft(String(value));
  }
  const commit = () => {
    const days = Number(draft);
    if (draft.trim() === "" || !Number.isInteger(days) || days < 0 || days > max) return setDraft(String(value));
    if (days !== value) onCommit(days);
  };
  return (
    <input
      type="number"
      inputMode="numeric"
      min={0}
      max={max}
      step={1}
      aria-label={label}
      value={draft}
      disabled={disabled}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={commit}
      onKeyDown={(e) => {
        if (e.key === "Enter") e.currentTarget.blur();
      }}
      className={`${settingsInputClass} max-w-20 shrink-0 text-right tabular-nums`}
    />
  );
}

function AboutMe({ notesSaves, info, onSaved }: { notesSaves: ReturnType<typeof aboutMeSaves>; info: AssistantState; onSaved: (notes: string) => void }) {
  const original = info.notes ?? info.notes_effective ?? "";
  const [text, setText] = useState(() => notesSaves.pending?.value ?? notesSaves.saved ?? original);
  const [base, setBase] = useState(() => notesSaves.saved ?? original);
  const [busy, setBusy] = useState(false);
  const changed = text !== base;
  const latest = useRef({ text, changed });
  latest.current = { text, changed };
  const editor = useRef({ generation: 0, mounted: false });

  const acknowledge = async (value: string, promise: Promise<boolean>, quiet: boolean, notify = true) => {
    const generation = editor.current.generation;
    if (editor.current.mounted) setBusy(true);
    const current = () => notesSaves.current(generation) && (quiet || editor.current.mounted);
    try {
      if (!await promise || !current()) return;
      if (editor.current.mounted) {
        setBase(value);
        onSaved(value);
        void refreshAssistant().catch(() => {});
      }
      if (notify) toast(t(quiet ? "settings-assistantsettings.about_saved" : "settings-assistantsettings.saved_new_chats"), "ok");
    } catch (e) {
      if (current() && (notify || latest.current.text === value)) toast(t("settings-assistantsettings.about_save_failed", { error: errorText(e) }), "error");
    } finally {
      if (current() && editor.current.mounted) setBusy(false);
    }
  };
  const save = (value = text, quiet = false) => acknowledge(value, notesSaves.save(value), quiet);

  useEffect(() => {
    editor.current = { generation: notesSaves.attach(), mounted: true };
    const pending = notesSaves.pending;
    if (pending) void acknowledge(pending.value, pending.promise, true, false);
    else if (notesSaves.saved !== undefined) { setBase(notesSaves.saved); onSaved(notesSaves.saved); }
    return () => {
      editor.current.mounted = false;
      const { text: value, changed: dirty } = latest.current;
      if (dirty || (notesSaves.pending && notesSaves.pending.value !== value)) void save(value, true);
      notesSaves.detach();
    };
  }, [notesSaves]);

  return (
    <div className="px-4 py-3">
      <div className="mb-2 flex items-center gap-2">
        <span className="flex-1 text-[13px] font-medium text-ink">{t("settings-assistantsettings.about_me")}</span>
        {info.notes === undefined && original && <span className="text-[11px] text-ink-3">{t("settings-assistantsettings.from_hub")}</span>}
      </div>
      <textarea
        className={cx(textareaClass, "min-h-[132px]")}
        rows={6}
        value={text}
        aria-label={t("settings-assistantsettings.about_me")}
        placeholder={t("settings-assistantsettings.about_placeholder")}
        onChange={(e) => setText(e.target.value)}
      />
      <div className="mt-2 flex items-start gap-3">
        <p className="min-w-0 flex-1 text-[11.5px] leading-relaxed text-ink-3">
          {t("settings-assistantsettings.about_note")}
          {info.notes === undefined && original ? t("settings-assistantsettings.about_note_hub") : ""}
        </p>
        {changed && <Button tone="quiet" disabled={busy} onClick={() => setText(base)}>{t("settings-assistantsettings.revert")}</Button>}
        <Button tone="primary" busy={busy} disabled={!changed} onClick={() => void save()}>{t("common.save")}</Button>
      </div>
    </div>
  );
}
