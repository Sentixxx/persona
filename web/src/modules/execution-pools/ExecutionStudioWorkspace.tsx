import { useCallback, useEffect, useRef, useState } from "react";
import type { ModulePageProps } from "../../core/module-host";
import { api, errorText } from "../../lib/api";
import { executionCatalog, executionChannels, type ChannelCatalogView, type ExecutionCatalog } from "../../lib/execution";
import {
  executionPools,
  executionTopology,
  type ExecutionPoolCatalogView,
  type ExecutionTopologyView,
} from "../../lib/execution-pools";
import type { ModelConfigurationBody } from "../../lib/model-config";
import { modelConfiguration } from "../../lib/model-config-execution";
import { navigate, useRoute } from "../../lib/router";
import { refresh, useStore } from "../../lib/store";
import { Button, cx, IconButton, Loading, toast } from "../../ui/atoms";
import { PoolsStudioView } from "./PoolsStudioView";
import { ProvidersStudioView } from "./ProvidersStudioView";
import { TopologyStudioView } from "./TopologyStudioView";
import { CLI_TOOLS, type emptyPoolDraft } from "./helpers";

type StudioTab = "pools" | "providers" | "topology";

function activeTabOf(route: ReturnType<typeof useRoute>): StudioTab {
  if (route.name === "module") {
    if (route.base === "providers") return "providers";
    if (route.base === "topology") return "topology";
  }
  return "pools";
}

export function ExecutionStudioWorkspace({ path, onToggleSidebar }: ModulePageProps) {
  const route = useRoute();
  const tab = activeTabOf(route);
  const machines = useStore((s) => s.machines);

  const [poolCatalog, setPoolCatalog] = useState<ExecutionPoolCatalogView | null>(null);
  const [channelCatalog, setChannelCatalog] = useState<ChannelCatalogView | null>(null);
  const [execCatalog, setExecCatalog] = useState<ExecutionCatalog | null>(null);
  const [topology, setTopology] = useState<ExecutionTopologyView | null>(null);
  const [modelConfig, setModelConfig] = useState<ModelConfigurationBody | null>(null);
  const [routingPools, setRoutingPools] = useState<{ triagePoolId?: string; namingPoolId?: string } | null>(null);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [jumpPoolId, setJumpPoolId] = useState<string | null>(path[0] || null);
  const [createPreset, setCreatePreset] = useState<(Parameters<typeof emptyPoolDraft>[0] & { nonce: number }) | null>(() => {
    const create = new URLSearchParams(location.search).get("create");
    if (create === "api") return { kind: "api", source: "gateway", nonce: Date.now() };
    if (create === "node") return { kind: "node", nonce: Date.now() };
    return null;
  });

  const loadSequence = useRef(0);
  const loadAll = useCallback(async (quiet = false) => {
    const sequence = ++loadSequence.current;
    const options = quiet ? { dedupe: false } : undefined;
    if (quiet) setRefreshing(true);
    else setLoading(true);
    try {
      const [pools, channels, catalog, topo, mc, routing] = await Promise.all([
        executionPools(options).catch(() => null),
        executionChannels().catch(() => null),
        executionCatalog().catch(() => null),
        executionTopology(options).catch(() => null),
        modelConfiguration(undefined, options).catch(() => null),
        api<{ config?: { triage_pool_id?: string; naming_pool_id?: string } }>("/assistant/routing", options).catch(() => null),
      ]);
      if (sequence !== loadSequence.current) return;
      if (pools) setPoolCatalog(pools);
      setChannelCatalog(channels);
      setExecCatalog(catalog);
      setTopology(topo);
      if (mc) setModelConfig(mc);
      setRoutingPools(
        routing?.config
          ? {
              triagePoolId: routing.config.triage_pool_id || "",
              namingPoolId: routing.config.naming_pool_id || "",
            }
          : null,
      );
    } catch (e) {
      if (sequence === loadSequence.current) toast(errorText(e), "error");
    } finally {
      if (sequence === loadSequence.current) {
        setLoading(false);
        setRefreshing(false);
      }
    }
  }, []);

  useEffect(() => {
    void loadAll(false);
    return () => { loadSequence.current++; };
  }, [loadAll]);

  const handleRefresh = async () => {
    await Promise.all([loadAll(true), Promise.resolve(refresh()).catch(() => undefined)]);
  };

  const openTab = (next: StudioTab, poolId?: string) => {
    if (poolId) setJumpPoolId(poolId);
    navigate(`/${next}`);
  };

  const tabItems: Array<{ id: StudioTab; label: string; count?: number }> = [
    { id: "pools", label: "能力池", count: poolCatalog?.pools?.length },
    { id: "providers", label: "提供商与网关", count: channelCatalog?.channels?.length },
    { id: "topology", label: "设备拓扑", count: topology?.zones?.length },
  ];

  const pageTitle =
    tab === "providers"
      ? "提供商与网关"
      : tab === "topology"
        ? "设备拓扑"
        : "能力池";

  const pageCountLabel =
    tab === "providers"
      ? `${channelCatalog?.channels?.length ?? 0} 个网关`
      : tab === "topology"
        ? `${topology?.zones?.length ?? 0} 个网络域 · ${machines.filter((m) => m.online).length}/${machines.length} 台在线`
        : `${poolCatalog?.pools?.length ?? 0} 个能力池`;

  return (
    <div className="flex h-full min-h-0 flex-1 flex-col bg-canvas">
      {/* Top Studio Header */}
      <header className="flex shrink-0 flex-wrap items-center justify-between gap-2 border-b border-hairline bg-surface px-4 py-2.5 lg:px-5">
        <div className="flex min-w-0 items-center gap-2.5">
          {onToggleSidebar && (
            <IconButton icon="sidebar" size={16} label="切换侧栏" onClick={onToggleSidebar} className="lg:hidden" />
          )}
          <h1 className="text-[15px] font-semibold text-ink">{pageTitle}</h1>
          <span className="text-[12px] text-ink-3">{pageCountLabel}</span>
        </div>

        <div className="flex items-center gap-2">
          <div className="hidden items-center rounded-control bg-field p-0.5 sm:inline-flex">
            {tabItems.map((item) => (
              <button
                key={item.id}
                type="button"
                onClick={() => openTab(item.id)}
                className={cx(
                  "rounded-control px-2.5 py-1 text-[12px] font-medium transition-colors",
                  tab === item.id ? "bg-surface text-ink shadow-xs" : "text-ink-3 hover:text-ink",
                )}
              >
                {item.label}
                {item.count !== undefined && item.count > 0 && (
                  <span className="ml-1 text-[11px] text-ink-3">{item.count}</span>
                )}
              </button>
            ))}
          </div>

          <Button size="sm" tone="secondary" icon="retry" busy={refreshing} onClick={() => void handleRefresh()}>
            刷新
          </Button>
        </div>
      </header>

      {loading ? (
        <div className="flex flex-1 items-center justify-center">
          <Loading />
        </div>
      ) : tab === "providers" ? (
        <ProvidersStudioView
          channelCatalog={channelCatalog}
          execCatalog={execCatalog}
          machines={machines}
          onReload={() => loadAll(true)}
          onCreatePoolForProvider={(channelName) => {
            const ch = channelCatalog?.channels?.find((c) => c.name === channelName);
            setCreatePreset({
              name: `${ch?.display_name || channelName} 网关池`,
              source: "gateway",
              provider: channelName,
              cliTool: "",
              model: ch?.models?.[0]?.canonical || "",
              nonce: Date.now(),
            });
            openTab("pools");
          }}
        />
      ) : tab === "topology" ? (
        <TopologyStudioView
          machines={machines}
          execCatalog={execCatalog}
          pools={poolCatalog?.pools ?? []}
          topology={topology}
          onReload={() => loadAll(true)}
          onOpenPool={(id) => openTab("pools", id)}
          onCreatePoolForLocal={(cliTool) => {
            const label = CLI_TOOLS.find((t) => t.id === cliTool)?.label || cliTool;
            setCreatePreset({ name: `${label} 本机登录`, source: "local", cliTool, nonce: Date.now() });
            openTab("pools");
          }}
        />
      ) : (
        <PoolsStudioView
          poolCatalog={poolCatalog}
          execCatalog={execCatalog}
          managedChannels={channelCatalog?.channels ?? []}
          topology={topology}
          modelConfig={modelConfig}
          routingPools={routingPools}
          machines={machines}
          initialPoolId={jumpPoolId}
          createPreset={createPreset}
          onReload={() => loadAll(true)}
          onOpenProviders={() => openTab("providers")}
          onOpenTopology={() => openTab("topology")}
        />
      )}
    </div>
  );
}
