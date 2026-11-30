import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { errorText } from "../../lib/api";
import {
  deleteExecutionChannel,
  isRevisionConflict,
  rollbackExecutionChannels,
  saveExecutionChannel,
  type ChannelCatalogView,
  type ChannelConfig,
  type ChannelEndpoint,
  type ChannelModel,
  type ExecutionCatalog,
  type ModelPolicyMode,
} from "../../lib/execution";
import { ago } from "../../lib/format";
import type { ProviderModel } from "../../lib/providers";
import type { Machine } from "../../lib/types";
import { Button, cx, Dialog, Pill, SECRET_INPUT, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ProviderMark } from "../../ui/model-panel/ProviderMark";
import {
  CLI_TOOLS,
  DEFAULT_MODEL_CHIPS,
  defaultProtocolsForModel,
  discoverGatewayModels,
  formatContextWindow,
  inferEngine,
  PROTOCOL_OPTIONS,
  testGatewayConnection,
} from "./helpers";

const inputCls =
  "h-9 w-full rounded-control bg-field px-3 text-[13px] text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";

const NAME_RE = /^[A-Za-z0-9_-]{1,40}$/;

interface ModelRowDraft {
  canonical: string;
  name?: string;
  context_window?: number;
  efforts?: string[];
  default_effort?: string;
  protocols: string[];
}

interface ChannelEditorDraft {
  isNew: boolean;
  name: string;
  display_name: string;
  base_url: string;
  storedBaseUrl?: string;
  storedAlias?: string;
  api_key: string;
  has_key: boolean;
  endpoints: ChannelEndpoint[];
  policyMode: ModelPolicyMode;
  models: ModelRowDraft[];
  newModelInput: string;
  share: "all" | "selected" | "none";
  scopeMachines: string[];
}

function emptyChannelDraft(): ChannelEditorDraft {
  return {
    isNew: true,
    name: "",
    display_name: "",
    base_url: "",
    api_key: "",
    has_key: false,
    endpoints: [
      { protocol: "anthropic_messages", api: true },
      { protocol: "openai_responses", api: true },
      { protocol: "gemini_native" },
    ],
    policyMode: "passthrough",
    models: [
      { canonical: "claude-sonnet-4-6", protocols: ["anthropic_messages"] },
      { canonical: "gpt-5.4", protocols: ["openai_responses"] },
      { canonical: "gemini-2.5-pro", protocols: ["gemini_native"] },
    ],
    newModelInput: "",
    share: "all",
    scopeMachines: [],
  };
}

function channelToDraft(ch: ChannelConfig, execCatalog: ExecutionCatalog | null): ChannelEditorDraft {
  const eps: ChannelEndpoint[] =
    ch.endpoints && ch.endpoints.length > 0
      ? ch.endpoints.map((e) => ({ ...e }))
      : [{ protocol: "anthropic_messages", api: true }];
  const epNames = eps.map((e) => e.protocol);
  const models: ModelRowDraft[] = (ch.models ?? []).map((m) => ({
    canonical: m.canonical,
    name: m.name,
    context_window: m.context_window,
    efforts: m.efforts,
    default_effort: m.default_effort,
    protocols: m.edges && m.edges.length > 0 ? m.edges.map((e) => e.protocol) : [...epNames],
  }));
  const policyMode: ModelPolicyMode =
    ch.model_policy?.mode ?? ((ch.models?.length ?? 0) === 0 ? "passthrough" : "fixed");
  const alias =
    ch.aliases?.[0]?.launcher ||
    execCatalog?.aliases?.find((a) => a.spec.channel === ch.name)?.launcher;
  return {
    isNew: false,
    name: ch.name,
    display_name: ch.display_name || "",
    base_url: ch.base_url || "",
    storedBaseUrl: ch.base_url || "",
    storedAlias: alias,
    api_key: "",
    has_key: Boolean(ch.has_key),
    endpoints: eps,
    policyMode,
    models,
    newModelInput: "",
    share: ch.share === "selected" ? "selected" : ch.share === "none" ? "none" : "all",
    scopeMachines: ch.scope_machines ? [...ch.scope_machines] : [],
  };
}

function discoveredToModelRow(m: ProviderModel, endpoints: readonly ChannelEndpoint[]): ModelRowDraft {
  const allowed = new Set(endpoints.map((e) => e.protocol));
  const guessed = defaultProtocolsForModel(m.id).filter((p) => allowed.size === 0 || allowed.has(p));
  const protocols = guessed.length > 0 ? guessed : endpoints.length > 0 ? [endpoints[0]!.protocol] : defaultProtocolsForModel(m.id);
  return {
    canonical: m.id,
    name: m.name || undefined,
    context_window: m.context_window,
    efforts: m.efforts,
    default_effort: m.default_effort,
    protocols,
  };
}

interface Props {
  channelCatalog: ChannelCatalogView | null;
  execCatalog: ExecutionCatalog | null;
  machines: readonly Machine[];
  onReload: () => Promise<void>;
  onCreatePoolForLocal: (cliTool: string) => void;
  onCreatePoolForProvider: (channelName: string) => void;
}

export function ProvidersStudioView({
  channelCatalog,
  execCatalog,
  machines,
  onReload,
  onCreatePoolForLocal,
  onCreatePoolForProvider,
}: Props) {
  const channels = channelCatalog?.channels ?? [];
  const rollbacks = channelCatalog?.rollbacks ?? [];
  const [editing, setEditing] = useState<ChannelEditorDraft | null>(null);
  const [removing, setRemoving] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  // Gateway discovery & connection probe state (inside editor dialog)
  const [discoverBusy, setDiscoverBusy] = useState(false);
  const [discoverError, setDiscoverError] = useState("");
  const [discovered, setDiscovered] = useState<ProviderModel[] | null>(null);
  const [discoverQuery, setDiscoverQuery] = useState("");
  const [testBusy, setTestBusy] = useState(false);
  const [testStatus, setTestStatus] = useState<{ ok: boolean; text: string } | null>(null);
  const autoDiscoverRef = useRef(false);

  const resetProbeState = () => {
    setDiscoverBusy(false);
    setDiscoverError("");
    setDiscovered(null);
    setDiscoverQuery("");
    setTestBusy(false);
    setTestStatus(null);
  };

  const openEditor = (draft: ChannelEditorDraft, autoDiscover = false) => {
    resetProbeState();
    autoDiscoverRef.current = autoDiscover;
    setEditing(draft);
  };

  const allMachines = useMemo(() => {
    const map = new Map<string, { id: string; name: string; online: boolean; channels: string[]; runtimes: string[] }>();
    for (const m of machines) {
      map.set(m.id, { id: m.id, name: m.name || m.id, online: Boolean(m.online), channels: [], runtimes: [] });
    }
    for (const r of execCatalog?.machines ?? []) {
      const prev = map.get(r.machine);
      map.set(r.machine, {
        id: r.machine,
        name: prev?.name || r.name || r.machine,
        online: Boolean(r.online),
        channels: r.channels ?? [],
        runtimes: r.runtimes ?? [],
      });
    }
    return Array.from(map.values());
  }, [machines, execCatalog]);

  const handleDiscover = useCallback(async (target: ChannelEditorDraft | null) => {
    if (!target) return;
    if (!target.base_url.trim()) {
      setDiscoverError("请先填写网关 Base URL");
      return;
    }
    if (!target.api_key.trim() && !target.storedAlias && !target.has_key) {
      setDiscoverError("请先填写 API Key（若网关免认证也可尝试继续）");
    } else {
      setDiscoverError("");
    }
    setDiscoverBusy(true);
    try {
      const res = await discoverGatewayModels({
        baseUrl: target.base_url,
        apiKey: target.api_key,
        storedAlias: target.storedAlias,
        storedBaseUrl: target.storedBaseUrl,
        endpoints: target.endpoints,
      });
      if (res.error) {
        setDiscoverError(res.error);
        if (res.models.length > 0) {
          setDiscovered(res.models);
        }
      } else {
        setDiscoverError("");
        setDiscovered(res.models);
        if (res.models.length === 0) {
          setDiscoverError("网关返回了空的模型列表，可手动输入模型 ID。");
        } else {
          toast(`已从网关拉取 ${res.models.length} 个模型`, "ok");
        }
      }
    } catch (e) {
      setDiscoverError(errorText(e));
    } finally {
      setDiscoverBusy(false);
    }
  }, []);

  useEffect(() => {
    if (editing && autoDiscoverRef.current) {
      autoDiscoverRef.current = false;
      void handleDiscover(editing);
    }
  }, [editing, handleDiscover]);

  const handleTestConnection = async () => {
    if (!editing) return;
    if (!editing.base_url.trim()) {
      setTestStatus({ ok: false, text: "请先填写网关 Base URL" });
      return;
    }
    setTestBusy(true);
    setTestStatus(null);
    try {
      const model = editing.models[0]?.canonical || discovered?.[0]?.id || "";
      const res = await testGatewayConnection({
        baseUrl: editing.base_url,
        apiKey: editing.api_key,
        storedAlias: editing.storedAlias,
        storedBaseUrl: editing.storedBaseUrl,
        endpoints: editing.endpoints,
        model,
      });
      if (res.ok) {
        setTestStatus({
          ok: true,
          text: `连接成功${res.ms ? ` (${res.ms}ms)` : ""}${res.auth ? ` · 认证方式 ${res.auth}` : ""}`,
        });
      } else {
        setTestStatus({ ok: false, text: res.error || "连接测试失败" });
      }
    } catch (e) {
      setTestStatus({ ok: false, text: errorText(e) });
    } finally {
      setTestBusy(false);
    }
  };

  const toggleEndpoint = (proto: string) => {
    if (!editing) return;
    const exists = editing.endpoints.some((e) => e.protocol === proto);
    const opt = PROTOCOL_OPTIONS.find((p) => p.id === proto);
    const next = exists
      ? editing.endpoints.filter((e) => e.protocol !== proto)
      : [...editing.endpoints, { protocol: proto, ...(opt?.supportsApi ? { api: true } : {}) }];
    setEditing({ ...editing, endpoints: next });
  };

  const addModelRow = (raw?: string) => {
    if (!editing) return;
    const name = (raw ?? editing.newModelInput).trim();
    if (!name || editing.models.some((m) => m.canonical === name)) return;
    setEditing({
      ...editing,
      models: [...editing.models, { canonical: name, protocols: defaultProtocolsForModel(name) }],
      newModelInput: raw ? editing.newModelInput : "",
    });
  };

  const toggleDiscoveredModel = (m: ProviderModel) => {
    if (!editing) return;
    const exists = editing.models.some((x) => x.canonical === m.id);
    if (exists) {
      setEditing({ ...editing, models: editing.models.filter((x) => x.canonical !== m.id) });
    } else {
      setEditing({ ...editing, models: [...editing.models, discoveredToModelRow(m, editing.endpoints)] });
    }
  };

  const importAllDiscovered = (replace: boolean) => {
    if (!editing || !discovered) return;
    const rows = discovered.map((m) => discoveredToModelRow(m, editing.endpoints));
    if (replace) {
      setEditing({ ...editing, models: rows });
      toast(`已替换为网关拉取的 ${rows.length} 个模型`, "ok");
      return;
    }
    const existing = new Set(editing.models.map((m) => m.canonical));
    const added = rows.filter((r) => !existing.has(r.canonical));
    setEditing({ ...editing, models: [...editing.models, ...added] });
    toast(`已追加导入 ${added.length} 个新模型`, "ok");
  };

  const toggleModelProtocol = (idx: number, proto: string) => {
    if (!editing) return;
    setEditing({
      ...editing,
      models: editing.models.map((m, i) => {
        if (i !== idx) return m;
        const has = m.protocols.includes(proto);
        const next = has ? m.protocols.filter((x) => x !== proto) : [...m.protocols, proto];
        return { ...m, protocols: next.length > 0 ? next : [proto] };
      }),
    });
  };

  const handleSave = async () => {
    if (!editing) return;
    const slug = editing.name.trim();
    if (!NAME_RE.test(slug)) {
      toast("提供商标识须为 1–40 位字母、数字、下划线或短横线", "error");
      return;
    }
    if (!editing.base_url.trim()) {
      toast("请填写网关 Base URL", "error");
      return;
    }
    if (editing.endpoints.length === 0) {
      toast("请至少勾选一种协议端点", "error");
      return;
    }
    if (editing.policyMode === "fixed" && editing.models.length === 0) {
      toast("固定可用模型列表模式下请至少添加一个模型", "error");
      return;
    }

    // Ensure union of endpoint protocols covers every configured model edge.
    const endpointMap = new Map(editing.endpoints.map((e) => [e.protocol, { ...e }]));
    for (const m of editing.models) {
      for (const p of m.protocols) {
        if (!endpointMap.has(p)) {
          const opt = PROTOCOL_OPTIONS.find((x) => x.id === p);
          endpointMap.set(p, { protocol: p, ...(opt?.supportsApi ? { api: true } : {}) });
        }
      }
    }

    const models: ChannelModel[] = editing.models.map((m) => ({
      canonical: m.canonical,
      ...(m.name ? { name: m.name } : {}),
      ...(m.context_window ? { context_window: m.context_window } : {}),
      ...(m.efforts && m.efforts.length > 0 ? { efforts: m.efforts } : {}),
      ...(m.default_effort ? { default_effort: m.default_effort } : {}),
      edges: m.protocols.map((p) => ({ protocol: p, tier: "native" })),
    }));

    const payload: ChannelConfig = {
      name: slug,
      display_name: editing.display_name.trim() || undefined,
      base_url: editing.base_url.trim(),
      ...(editing.api_key.trim() ? { api_key: editing.api_key.trim() } : {}),
      endpoints: Array.from(endpointMap.values()),
      models,
      model_policy: { mode: editing.policyMode },
      share: editing.share,
      scope_machines: editing.share === "selected" ? editing.scopeMachines : undefined,
    };

    setBusy(true);
    try {
      await saveExecutionChannel(payload, channelCatalog?.revision);
      toast(`已保存提供商「${payload.display_name || payload.name}」`, "ok");
      setEditing(null);
      resetProbeState();
      await onReload();
    } catch (e) {
      if (isRevisionConflict(e)) {
        toast("提供商配置已被其他更改更新，已刷新最新状态", "error");
        await onReload();
      } else {
        toast(errorText(e), "error");
      }
    } finally {
      setBusy(false);
    }
  };

  const handleDelete = async (name: string) => {
    if (!channelCatalog) return;
    setBusy(true);
    try {
      await deleteExecutionChannel(name, channelCatalog.revision);
      toast(`已删除提供商「${name}」`, "ok");
      setRemoving(null);
      await onReload();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const handleRollback = async (rev?: number) => {
    setBusy(true);
    try {
      await rollbackExecutionChannels(rev);
      toast("已回滚提供商与网关配置", "ok");
      await onReload();
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setBusy(false);
    }
  };

  const filteredDiscovered = useMemo(() => {
    if (!discovered) return [];
    const q = discoverQuery.trim().toLowerCase();
    if (!q) return discovered;
    return discovered.filter(
      (m) => m.id.toLowerCase().includes(q) || (m.name && m.name.toLowerCase().includes(q)),
    );
  }, [discovered, discoverQuery]);

  return (
    <div className="min-h-0 flex-1 overflow-y-auto px-5 py-5 lg:px-8">
      <div className="mx-auto max-w-4xl space-y-8">
        {/* Section 1: Local Machine Native Sign-ins */}
        <section className="space-y-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-[14px] font-semibold text-ink">本机登录态（零配置使用本地机器）</h2>
              <p className="mt-0.5 text-[12px] text-ink-3">
                已登录的本地 CLI 运行时由在线机器自动上报，无需填写 API Key 即可直接在能力池中调用。
              </p>
            </div>
          </div>

          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            {CLI_TOOLS.map((tool) => {
              const readyOn = allMachines.filter(
                (m) => m.online && (m.channels.includes(`native:${tool.id}`) || m.runtimes.includes(tool.id)),
              );
              return (
                <div
                  key={tool.id}
                  className="flex items-start justify-between gap-3 rounded-card border border-hairline bg-surface/65 p-3.5"
                >
                  <div className="flex min-w-0 items-start gap-2.5">
                    <span className="flex h-8 w-8 shrink-0 items-center justify-center rounded-control bg-field">
                      <ProviderMark engine={tool.id} size={16} />
                    </span>
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <span className="text-[13px] font-medium text-ink">{tool.label}</span>
                        <span className="font-mono text-[11px] text-ink-3">native:{tool.id}</span>
                      </div>
                      <p className="mt-0.5 text-[11.5px] text-ink-3">{tool.hint}</p>
                      <div className="mt-2 flex flex-wrap gap-1.5">
                        {readyOn.length > 0 ? (
                          readyOn.map((m) => (
                            <span
                              key={m.id}
                              className="inline-flex items-center gap-1 rounded-full bg-emerald-500/12 px-2 py-0.5 text-[11px] text-emerald-700 dark:text-emerald-300"
                            >
                              <span className="h-1.5 w-1.5 rounded-full bg-emerald-500" />
                              {m.name}
                            </span>
                          ))
                        ) : (
                          <span className="text-[11px] text-ink-3">暂无在线机器上报此 CLI</span>
                        )}
                      </div>
                    </div>
                  </div>
                  <Button size="sm" tone="quiet" onClick={() => onCreatePoolForLocal(tool.id)}>
                    建能力池
                  </Button>
                </div>
              );
            })}
          </div>
        </section>

        {/* Section 2: Managed API Gateways / Providers */}
        <section className="space-y-3 border-t border-hairline pt-6">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div>
              <h2 className="text-[14px] font-semibold text-ink">API 提供商与反代网关</h2>
              <p className="mt-0.5 text-[12px] text-ink-3">
                配置统一网关 Base URL、API Key、协议端点，并支持自动从网关 `/v1/models` 拉取可用模型列表。
              </p>
            </div>
            <Button size="sm" tone="primary" icon="plus" onClick={() => openEditor(emptyChannelDraft())}>
              添加提供商 / 网关
            </Button>
          </div>

          {channels.length === 0 ? (
            <div className="rounded-card border border-dashed border-hairline bg-surface/40 px-6 py-10 text-center">
              <Icon name="plug" size={24} className="mx-auto text-ink-3" />
              <p className="mt-2.5 text-[13px] font-medium text-ink">尚未配置 API 提供商或反代网关</p>
              <p className="mt-1 text-[12px] text-ink-3">
                添加 OpenAI / Anthropic / Gemini 兼容网关并从网关自动拉取可用模型后，可在能力池中与本机登录态混合编排。
              </p>
              <Button className="mt-4" size="sm" tone="primary" icon="plus" onClick={() => openEditor(emptyChannelDraft())}>
                添加第一个提供商
              </Button>
            </div>
          ) : (
            <div className="space-y-3">
              {channels.map((ch) => (
                <div key={ch.name} className="rounded-card border border-hairline bg-surface/70 p-4">
                  <div className="flex flex-wrap items-start justify-between gap-3">
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-2">
                        <span className="text-[14px] font-semibold text-ink">{ch.display_name || ch.name}</span>
                        <span className="font-mono text-[11.5px] text-ink-3">{ch.name}</span>
                        {ch.has_key && <Pill>已配置 Key</Pill>}
                        <Pill>{ch.model_policy?.mode === "fixed" ? "固定模型白名单" : "透传全部模型"}</Pill>
                      </div>
                      <div className="mt-1 font-mono text-[12px] text-ink-2">{ch.base_url}</div>
                    </div>

                    <div className="flex shrink-0 flex-wrap items-center gap-1.5">
                      <Button
                        size="sm"
                        tone="secondary"
                        icon="download"
                        onClick={() => openEditor(channelToDraft(ch, execCatalog), true)}
                      >
                        拉取模型
                      </Button>
                      <Button size="sm" tone="secondary" onClick={() => onCreatePoolForProvider(ch.name)}>
                        建能力池
                      </Button>
                      <Button size="sm" tone="secondary" onClick={() => openEditor(channelToDraft(ch, execCatalog))}>
                        编辑
                      </Button>
                      {removing === ch.name ? (
                        <>
                          <Button size="sm" tone="quiet" disabled={busy} onClick={() => setRemoving(null)}>
                            取消
                          </Button>
                          <Button size="sm" tone="danger" busy={busy} onClick={() => void handleDelete(ch.name)}>
                            确认删除
                          </Button>
                        </>
                      ) : (
                        <Button size="sm" tone="quiet" disabled={busy} onClick={() => setRemoving(ch.name)}>
                          <span className="text-red-500">删除</span>
                        </Button>
                      )}
                    </div>
                  </div>

                  {/* Protocols */}
                  <div className="mt-3 flex flex-wrap items-center gap-1.5">
                    {ch.endpoints.map((ep) => {
                      const meta = PROTOCOL_OPTIONS.find((p) => p.id === ep.protocol);
                      return (
                        <span
                          key={ep.protocol}
                          className="rounded-control border border-hairline bg-field/60 px-2 py-0.5 text-[11px] text-ink-2"
                        >
                          {meta?.label || ep.protocol}
                          {ep.api ? " · 直连 API" : ""}
                        </span>
                      );
                    })}
                    <span className="ml-auto text-[11.5px] text-ink-3">
                      {ch.share === "selected"
                        ? `仅限 ${ch.scope_machines?.length ?? 0} 台机器`
                        : ch.share === "none"
                          ? "仅 Hub 直连"
                          : "所有机器可用"}
                    </span>
                  </div>

                  {/* Available Models */}
                  {ch.models && ch.models.length > 0 && (
                    <div className="mt-2.5 flex flex-wrap items-center gap-1.5 border-t border-hairline/70 pt-2.5">
                      <span className="text-[11.5px] text-ink-3">可用模型 ({ch.models.length})：</span>
                      {ch.models.map((m) => {
                        const eng = inferEngine([m.canonical]);
                        const ctx = formatContextWindow(m.context_window);
                        return (
                          <span
                            key={m.canonical}
                            className="inline-flex items-center gap-1 rounded-control bg-field px-2 py-0.5 font-mono text-[11.5px] text-ink"
                          >
                            {eng && <ProviderMark engine={eng} size={11} />}
                            {m.canonical}
                            {ctx && <span className="text-[10px] text-ink-3">{ctx}</span>}
                          </span>
                        );
                      })}
                    </div>
                  )}
                </div>
              ))}
            </div>
          )}

          {/* Rollback history */}
          {rollbacks.length > 0 && (
            <div className="rounded-card border border-hairline bg-surface/50 p-4">
              <div className="flex items-center justify-between">
                <span className="text-[12.5px] font-medium text-ink-2">网关变更历史（最近 {Math.min(rollbacks.length, 6)} 条）</span>
                <Button size="sm" tone="quiet" icon="undo" disabled={busy} onClick={() => void handleRollback()}>
                  撤销上次更改
                </Button>
              </div>
              <div className="mt-2 space-y-1">
                {rollbacks.slice(0, 6).map((rev) => (
                  <div key={rev.revision} className="flex items-center justify-between rounded-control bg-field/60 px-3 py-1.5 text-[12px]">
                    <span className="truncate text-ink-2">
                      <span className="font-mono text-ink-3">r{rev.revision}</span> · {rev.action}{" "}
                      {rev.channel || rev.channels.join(", ")} · <span className="text-ink-3">{ago(rev.at)}</span>
                    </span>
                    <Button size="sm" tone="quiet" disabled={busy} onClick={() => void handleRollback(rev.revision)}>
                      回滚
                    </Button>
                  </div>
                ))}
              </div>
            </div>
          )}
        </section>
      </div>

      {/* Add / Edit Provider Dialog */}
      {editing && (
        <Dialog
          open
          onClose={() => {
            setEditing(null);
            resetProbeState();
          }}
          width={660}
          title={editing.isNew ? "添加提供商 / API 网关" : `编辑提供商：${editing.display_name || editing.name}`}
          footer={
            <>
              <Button
                tone="quiet"
                onClick={() => {
                  setEditing(null);
                  resetProbeState();
                }}
              >
                取消
              </Button>
              <Button tone="primary" busy={busy} onClick={() => void handleSave()}>
                保存提供商
              </Button>
            </>
          }
        >
          <div className="flex max-h-[70vh] flex-col gap-4 overflow-y-auto pr-1 text-[13px]">
            <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
              <label className="space-y-1">
                <span className="text-[12px] font-medium text-ink-2">标识名 (slug) *</span>
                <input
                  className={cx(inputCls, "font-mono")}
                  placeholder="demo-gateway"
                  value={editing.name}
                  disabled={!editing.isNew || busy}
                  onChange={(e) => setEditing({ ...editing, name: e.target.value })}
                  spellCheck={false}
                />
              </label>
              <label className="space-y-1">
                <span className="text-[12px] font-medium text-ink-2">显示名称</span>
                <input
                  className={inputCls}
                  placeholder="例如：Demo 反代网关"
                  value={editing.display_name}
                  disabled={busy}
                  onChange={(e) => setEditing({ ...editing, display_name: e.target.value })}
                />
              </label>
            </div>

            <label className="space-y-1">
              <span className="text-[12px] font-medium text-ink-2">网关 Base URL *</span>
              <input
                className={cx(inputCls, "font-mono")}
                placeholder="https://api.example.com"
                value={editing.base_url}
                disabled={busy}
                onChange={(e) => setEditing({ ...editing, base_url: e.target.value })}
                spellCheck={false}
              />
            </label>

            <label className="space-y-1">
              <span className="text-[12px] font-medium text-ink-2">
                API Key {editing.has_key ? "（留空则保持已保存的 Key）" : ""}
              </span>
              <input
                type="password"
                {...SECRET_INPUT}
                className={cx(inputCls, "font-mono")}
                placeholder={editing.has_key ? "••••••••（已配置）" : "sk-..."}
                value={editing.api_key}
                disabled={busy}
                onChange={(e) => setEditing({ ...editing, api_key: e.target.value })}
              />
            </label>

            {/* Protocols */}
            <div className="space-y-1.5">
              <span className="text-[12px] font-medium text-ink-2">支持的协议端点</span>
              <div className="flex flex-wrap gap-2">
                {PROTOCOL_OPTIONS.map((p) => {
                  const active = editing.endpoints.some((e) => e.protocol === p.id);
                  return (
                    <button
                      key={p.id}
                      type="button"
                      onClick={() => toggleEndpoint(p.id)}
                      className={cx(
                        "rounded-control border px-2.5 py-1 text-[12px] font-medium transition-colors",
                        active ? "border-ink bg-surface text-ink" : "border-hairline bg-field/50 text-ink-3",
                      )}
                    >
                      {p.label}
                    </button>
                  );
                })}
              </div>
            </div>

            {/* Live Gateway Probe & Auto Model Discovery */}
            <div className="flex flex-wrap items-center gap-2">
              <Button
                size="sm"
                tone="primary"
                icon="download"
                busy={discoverBusy}
                disabled={busy || !editing.base_url.trim()}
                onClick={() => void handleDiscover(editing)}
              >
                从网关自动拉取模型
              </Button>
              <Button
                size="sm"
                tone="secondary"
                icon="play"
                busy={testBusy}
                disabled={busy || !editing.base_url.trim()}
                onClick={() => void handleTestConnection()}
              >
                测试连接
              </Button>
              {testStatus && (
                <span
                  className={cx(
                    "text-[12px]",
                    testStatus.ok ? "text-emerald-600 dark:text-emerald-400" : "text-red-500",
                  )}
                >
                  {testStatus.text}
                </span>
              )}
            </div>

            {discoverError && (
              <div className="rounded-control border border-red-500/30 bg-red-500/8 px-3 py-2 text-[12px] text-red-600 dark:text-red-400">
                {discoverError}
              </div>
            )}

            {/* Discovered Models Picker */}
            {discovered && discovered.length > 0 && (
              <div className="space-y-2 rounded-card border border-hairline bg-surface p-3.5">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="flex items-center gap-2">
                    <span className="text-[12.5px] font-semibold text-ink">
                      网关已发现 {discovered.length} 个模型
                    </span>
                    <Pill>
                      已选 {discovered.filter((m) => editing.models.some((x) => x.canonical === m.id)).length}
                    </Pill>
                  </div>
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Button size="sm" tone="secondary" onClick={() => importAllDiscovered(false)}>
                      追加全部
                    </Button>
                    <Button size="sm" tone="quiet" onClick={() => importAllDiscovered(true)}>
                      覆盖当前列表
                    </Button>
                    <Button size="sm" tone="quiet" onClick={() => setDiscovered(null)}>
                      收起
                    </Button>
                  </div>
                </div>

                {discovered.length > 6 && (
                  <input
                    className={cx(inputCls, "h-8 text-[12px]")}
                    placeholder="按模型 ID 或名称筛选…"
                    value={discoverQuery}
                    onChange={(e) => setDiscoverQuery(e.target.value)}
                  />
                )}

                <div className="max-h-48 space-y-1 overflow-y-auto pr-1">
                  {filteredDiscovered.map((m) => {
                    const checked = editing.models.some((x) => x.canonical === m.id);
                    const eng = inferEngine([m.id, m.name]);
                    const ctx = formatContextWindow(m.context_window);
                    return (
                      <button
                        key={m.id}
                        type="button"
                        onClick={() => toggleDiscoveredModel(m)}
                        className={cx(
                          "flex w-full items-center justify-between gap-2 rounded-control px-2.5 py-1.5 text-left text-[12px] transition-colors",
                          checked ? "bg-field text-ink ring-1 ring-inset ring-ink/30" : "hover:bg-hover/70 text-ink-2",
                        )}
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <span
                            className={cx(
                              "flex h-4 w-4 shrink-0 items-center justify-center rounded border text-[10px]",
                              checked
                                ? "border-ink bg-ink text-canvas"
                                : "border-hairline bg-surface text-transparent",
                            )}
                          >
                            <Icon name="check" size={10} />
                          </span>
                          {eng && <ProviderMark engine={eng} size={12} />}
                          <span className="truncate font-mono text-ink">{m.id}</span>
                          {m.name && m.name !== m.id && (
                            <span className="truncate text-[11px] text-ink-3">{m.name}</span>
                          )}
                        </div>
                        <div className="flex shrink-0 items-center gap-1.5 text-[11px] text-ink-3">
                          {ctx && <span>{ctx}</span>}
                          {m.efforts && m.efforts.length > 0 && <span>思考</span>}
                        </div>
                      </button>
                    );
                  })}
                  {filteredDiscovered.length === 0 && (
                    <div className="py-3 text-center text-[12px] text-ink-3">没有匹配的模型</div>
                  )}
                </div>
              </div>
            )}

            {/* Available Models */}
            <div className="space-y-2 rounded-card border border-hairline bg-surface/50 p-3.5">
              <div className="flex flex-wrap items-center justify-between gap-2">
                <span className="text-[12.5px] font-medium text-ink">
                  已配置可用模型（{editing.models.length}）
                </span>
                <div className="inline-flex rounded-control bg-field p-0.5 text-[11.5px]">
                  <button
                    type="button"
                    onClick={() => setEditing({ ...editing, policyMode: "passthrough" })}
                    className={cx(
                      "rounded-control px-2.5 py-1",
                      editing.policyMode === "passthrough" ? "bg-surface text-ink shadow-xs" : "text-ink-3",
                    )}
                  >
                    透传（允许任意模型）
                  </button>
                  <button
                    type="button"
                    onClick={() => setEditing({ ...editing, policyMode: "fixed" })}
                    className={cx(
                      "rounded-control px-2.5 py-1",
                      editing.policyMode === "fixed" ? "bg-surface text-ink shadow-xs" : "text-ink-3",
                    )}
                  >
                    固定可用列表
                  </button>
                </div>
              </div>

              <div className="flex gap-2">
                <input
                  className={cx(inputCls, "flex-1 font-mono")}
                  placeholder="手动输入模型 ID 回车添加，例如 claude-sonnet-4-6"
                  value={editing.newModelInput}
                  onChange={(e) => setEditing({ ...editing, newModelInput: e.target.value })}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.preventDefault();
                      addModelRow();
                    }
                  }}
                  spellCheck={false}
                />
                <Button size="sm" tone="secondary" icon="plus" onClick={() => addModelRow()}>
                  添加
                </Button>
              </div>

              {/* Quick preset chips */}
              <div className="flex flex-wrap gap-1.5">
                {DEFAULT_MODEL_CHIPS.filter((m) => !editing.models.some((x) => x.canonical === m)).map((m) => (
                  <button
                    key={m}
                    type="button"
                    onClick={() => addModelRow(m)}
                    className="rounded-control border border-dashed border-hairline px-2 py-0.5 font-mono text-[11px] text-ink-3 hover:border-ink hover:text-ink"
                  >
                    + {m}
                  </button>
                ))}
              </div>

              {editing.models.length > 0 && (
                <div className="max-h-52 space-y-1.5 overflow-y-auto pt-1 pr-1">
                  {editing.models.map((m, idx) => (
                    <div
                      key={m.canonical}
                      className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-field/70 px-2.5 py-1.5"
                    >
                      <span className="inline-flex items-center gap-1.5 font-mono text-[12px] text-ink">
                        {inferEngine([m.canonical]) && <ProviderMark engine={inferEngine([m.canonical])} size={12} />}
                        {m.canonical}
                        {m.context_window && (
                          <span className="text-[10.5px] text-ink-3">{formatContextWindow(m.context_window)}</span>
                        )}
                      </span>
                      <div className="flex flex-wrap items-center gap-1">
                        {PROTOCOL_OPTIONS.map((p) => {
                          const on = m.protocols.includes(p.id);
                          return (
                            <button
                              key={p.id}
                              type="button"
                              onClick={() => toggleModelProtocol(idx, p.id)}
                              className={cx(
                                "rounded px-1.5 py-0.5 text-[10.5px]",
                                on ? "bg-surface text-ink ring-1 ring-inset ring-[var(--hairline)]" : "text-ink-3 hover:text-ink",
                              )}
                            >
                              {p.short}
                            </button>
                          );
                        })}
                        <button
                          type="button"
                          className="ml-1 text-[11px] text-red-500 hover:underline"
                          onClick={() =>
                            setEditing({ ...editing, models: editing.models.filter((_, i) => i !== idx) })
                          }
                        >
                          移除
                        </button>
                      </div>
                    </div>
                  ))}
                </div>
              )}
            </div>

            {/* Machine Scope */}
            <div className="space-y-2">
              <span className="text-[12px] font-medium text-ink-2">机器使用范围</span>
              <div className="flex flex-wrap gap-2">
                {([
                  { id: "all", label: "所有机器可用" },
                  { id: "selected", label: "仅指定机器" },
                  { id: "none", label: "仅 Hub 直连" },
                ] as const).map((opt) => (
                  <button
                    key={opt.id}
                    type="button"
                    onClick={() => setEditing({ ...editing, share: opt.id })}
                    className={cx(
                      "rounded-control border px-2.5 py-1 text-[12px]",
                      editing.share === opt.id ? "border-ink bg-surface text-ink" : "border-hairline text-ink-3",
                    )}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>
              {editing.share === "selected" && (
                <div className="flex flex-wrap gap-1.5 pt-1">
                  {allMachines.map((m) => {
                    const picked = editing.scopeMachines.includes(m.id);
                    return (
                      <button
                        key={m.id}
                        type="button"
                        onClick={() =>
                          setEditing({
                            ...editing,
                            scopeMachines: picked
                              ? editing.scopeMachines.filter((x) => x !== m.id)
                              : [...editing.scopeMachines, m.id],
                          })
                        }
                        className={cx(
                          "inline-flex items-center gap-1.5 rounded-control border px-2.5 py-1 text-[12px]",
                          picked ? "border-ink bg-surface text-ink" : "border-hairline bg-field/50 text-ink-3",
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
          </div>
        </Dialog>
      )}
    </div>
  );
}
