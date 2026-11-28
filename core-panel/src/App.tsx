import React, { useCallback, useEffect, useState } from "react";
import {
  ApiError,
  fetchCatalog,
  fetchHealth,
  fetchMachines,
  fetchManagedChannels,
  fetchPools,
  fetchSessions,
  fetchTopology,
  fetchWorkTree,
  getStoredToken,
  setStoredToken,
  type ExecutionCatalog,
  type ExecutionPoolCatalogView,
  type ExecutionTopologyView,
  type HealthView,
  type MachineSummary,
  type ManagedChannelCatalogView,
  type SessionSummary,
  type WorkTreeView,
} from "./api";
import { ChannelsView } from "./ChannelsView";
import { getDict, loadLang, saveLang, type Lang } from "./i18n";
import { IconFolder, IconGlobe, IconLayers, IconMoon, IconRefresh, IconServer, IconSun, IconTerminal } from "./Icons";
import { PoolsView } from "./PoolsView";
import { ProjectsView } from "./ProjectsView";
import { SessionsView } from "./SessionsView";
import { TopologyView } from "./TopologyView";

type Page = "projects" | "pools" | "topology" | "sessions" | "providers";

function readInitialPage(): Page {
  const path = window.location.pathname.replace(/^\/+|\/+$/g, "");
  if (path === "projects" || path === "topology" || path === "sessions" || path === "providers" || path === "pools") {
    return path;
  }
  if (path === "machines") return "topology";
  if (path === "channels") return "providers";
  return "projects";
}

export function App() {
  const [lang, setLang] = useState<Lang>(() => loadLang());
  const [dark, setDark] = useState<boolean>(() => {
    try {
      const saved = localStorage.getItem("persona_core_panel_theme");
      if (saved === "dark") return true;
      if (saved === "light") return false;
    } catch {
      // ignore
    }
    return window.matchMedia?.("(prefers-color-scheme: dark)").matches ?? false;
  });

  const [token, setToken] = useState<string>(() => {
    const params = new URLSearchParams(window.location.search);
    const qTok = params.get("token");
    if (qTok) {
      setStoredToken(qTok);
      params.delete("token");
      const clean = `${window.location.pathname}${params.toString() ? `?${params.toString()}` : ""}`;
      window.history.replaceState({}, "", clean);
      return qTok;
    }
    return getStoredToken();
  });

  const [tokenInput, setTokenInput] = useState("");
  const [authErr, setAuthErr] = useState("");
  const [authed, setAuthed] = useState<boolean>(false);
  const [checking, setChecking] = useState<boolean>(Boolean(token));

  const [page, setPage] = useState<Page>(() => readInitialPage());
  const [jumpPoolId, setJumpPoolId] = useState<string | null>(null);

  const [health, setHealth] = useState<HealthView | null>(null);
  const [poolCatalog, setPoolCatalog] = useState<ExecutionPoolCatalogView | null>(null);
  const [execCatalog, setExecCatalog] = useState<ExecutionCatalog | null>(null);
  const [managedView, setManagedView] = useState<ManagedChannelCatalogView | null>(null);
  const [topology, setTopology] = useState<ExecutionTopologyView | null>(null);
  const [workTree, setWorkTree] = useState<WorkTreeView | null>(null);
  const [machines, setMachines] = useState<MachineSummary[]>([]);
  const [sessions, setSessions] = useState<SessionSummary[]>([]);
  const [loading, setLoading] = useState(false);
  const [toast, setToast] = useState<{ msg: string; error?: boolean } | null>(null);

  const d = getDict(lang);

  useEffect(() => {
    document.documentElement.classList.toggle("dark", dark);
    try {
      localStorage.setItem("persona_core_panel_theme", dark ? "dark" : "light");
    } catch {
      // ignore
    }
  }, [dark]);

  const showToast = useCallback((msg: string, isError = false) => {
    setToast({ msg, error: isError });
  }, []);

  useEffect(() => {
    if (!toast) return;
    const t = setTimeout(() => setToast(null), 2800);
    return () => clearTimeout(t);
  }, [toast]);

  const navigate = useCallback((next: Page, poolId?: string) => {
    setPage(next);
    if (poolId) setJumpPoolId(poolId);
    const target = `/${next}`;
    if (window.location.pathname !== target) {
      window.history.pushState({}, "", target);
    }
  }, []);

  useEffect(() => {
    const onPop = () => setPage(readInitialPage());
    window.addEventListener("popstate", onPop);
    return () => window.removeEventListener("popstate", onPop);
  }, []);

  const loadAll = useCallback(async () => {
    setLoading(true);
    try {
      const [h, pools, cat, managed, topo, wt, mach, sess] = await Promise.all([
        fetchHealth().catch(() => null),
        fetchPools(),
        fetchCatalog().catch(() => null),
        fetchManagedChannels().catch(() => null),
        fetchTopology().catch(() => null),
        fetchWorkTree().catch(() => null),
        fetchMachines().catch(() => ({ machines: [] })),
        fetchSessions().catch(() => ({ sessions: [] })),
      ]);
      setHealth(h);
      setPoolCatalog(pools);
      setExecCatalog(cat);
      setManagedView(managed);
      setTopology(topo);
      setWorkTree(wt);
      setMachines(mach.machines ?? []);
      setSessions(sess.sessions ?? []);
      setAuthed(true);
    } catch (e) {
      if (e instanceof ApiError && e.status === 401) {
        setAuthed(false);
        setStoredToken("");
        setToken("");
        setAuthErr("Token 无效或已过期");
      } else {
        showToast(e instanceof Error ? e.message : String(e), true);
      }
    } finally {
      setLoading(false);
      setChecking(false);
    }
  }, [showToast]);

  useEffect(() => {
    if (token) {
      loadAll();
    } else {
      setChecking(false);
      setAuthed(false);
    }
  }, [token, loadAll]);

  const handleSignIn = async (e: React.FormEvent) => {
    e.preventDefault();
    const candidate = tokenInput.trim();
    if (!candidate) return;
    setAuthErr("");
    setChecking(true);
    try {
      await fetchPools(candidate);
      setStoredToken(candidate);
      setToken(candidate);
      setTokenInput("");
    } catch (err) {
      setAuthErr(err instanceof Error ? err.message : "认证失败");
      setChecking(false);
    }
  };

  const handleSignOut = () => {
    setStoredToken("");
    setToken("");
    setAuthed(false);
    setPoolCatalog(null);
  };

  if (!authed) {
    return (
      <div className="auth-wrap">
        <form className="auth-card" onSubmit={handleSignIn}>
          <div style={{ display: "flex", alignItems: "center", gap: 10 }}>
            <div className="brand-mark">
              <IconLayers size={15} />
            </div>
            <div>
              <div style={{ fontWeight: 650, fontSize: 15 }}>{d.signInTitle}</div>
              <div style={{ fontSize: 12, color: "var(--ink-3)" }}>persona_core_only</div>
            </div>
          </div>
          <p style={{ margin: 0, fontSize: 12.5, color: "var(--ink-2)" }}>{d.signInDesc}</p>
          <input
            type="password"
            className="field-input mono"
            placeholder={d.tokenPlaceholder}
            value={tokenInput}
            onChange={(e) => setTokenInput(e.target.value)}
            autoFocus
          />
          {authErr && <div style={{ fontSize: 12, color: "var(--red)" }}>{authErr}</div>}
          <button type="submit" className="btn primary" disabled={checking || !tokenInput.trim()}>
            {checking ? "…" : d.connect}
          </button>
        </form>
      </div>
    );
  }

  const pageMeta: Record<Page, { title: string; subtitle: string }> = {
    projects: {
      title: lang === "zh" ? "项目工作树" : "Projects",
      subtitle:
        lang === "zh"
          ? `${workTree?.projects.length ?? 0} 个项目 · ${workTree?.issues.length ?? 0} 个 Issue · ${workTree?.sessions.length ?? 0} 个会话`
          : `${workTree?.projects.length ?? 0} projects · ${workTree?.issues.length ?? 0} issues · ${workTree?.sessions.length ?? 0} sessions`,
    },
    pools: {
      title: d.navPools,
      subtitle: `${poolCatalog?.pools.length ?? 0} ${d.poolsCount}`,
    },
    topology: {
      title: lang === "zh" ? "设备拓扑" : "Topology",
      subtitle:
        lang === "zh"
          ? `${topology?.zones.length ?? 0} 个网络域 · ${machines.length} 台在线机器`
          : `${topology?.zones.length ?? 0} zones · ${machines.length} online machines`,
    },
    sessions: { title: d.sessionsTitle, subtitle: d.sessionsSub },
    providers: { title: d.providersTitle, subtitle: d.providersSub },
  };

  return (
    <div className="app-shell">
      <nav className="sidebar">
        <div className="brand">
          <div className="brand-mark">
            <IconLayers size={14} />
          </div>
          <span className="brand-title">{d.brand}</span>
          <span className="brand-pill">{d.coreTag}</span>
        </div>

        <div>
          <div className="nav-section-label">{d.sectionWorkspace}</div>
          <div className="nav-list">
            <button className={`nav-item${page === "projects" ? " active" : ""}`} onClick={() => navigate("projects")}>
              <IconFolder size={15} />
              <span className="nav-label">{lang === "zh" ? "项目" : "Projects"}</span>
              <span className="nav-badge">{workTree?.projects.length ?? 0}</span>
            </button>
            <button className={`nav-item${page === "pools" ? " active" : ""}`} onClick={() => navigate("pools")}>
              <IconLayers size={15} />
              <span className="nav-label">{d.navPools}</span>
              <span className="nav-badge">{poolCatalog?.pools.length ?? 0}</span>
            </button>
            <button className={`nav-item${page === "sessions" ? " active" : ""}`} onClick={() => navigate("sessions")}>
              <IconTerminal size={15} />
              <span className="nav-label">{d.navSessions}</span>
              <span className="nav-badge">{sessions.length}</span>
            </button>
          </div>
        </div>

        <div>
          <div className="nav-section-label">{d.sectionInfra}</div>
          <div className="nav-list">
            <button className={`nav-item${page === "topology" ? " active" : ""}`} onClick={() => navigate("topology")}>
              <IconServer size={15} />
              <span className="nav-label">{lang === "zh" ? "设备拓扑" : "Topology"}</span>
              <span className="nav-badge">{topology?.zones.length ?? 0}</span>
            </button>
            <button className={`nav-item${page === "providers" ? " active" : ""}`} onClick={() => navigate("providers")}>
              <IconGlobe size={15} />
              <span className="nav-label">{d.navProviders}</span>
              <span className="nav-badge">{managedView?.channels.length ?? 0}</span>
            </button>
          </div>
        </div>

        <div className="sidebar-footer">
          <div className="sidebar-status">
            <span className="status-dot green" />
            <span>{health?.version ? `v${health.version}` : d.connected}</span>
          </div>
          <div className="sidebar-actions">
            <button className="btn quiet sm" onClick={() => setDark((v) => !v)} title="Theme">
              {dark ? <IconSun /> : <IconMoon />}
            </button>
            <button
              className="btn quiet sm"
              onClick={() => {
                const next = lang === "zh" ? "en" : "zh";
                setLang(next);
                saveLang(next);
              }}
            >
              {lang === "zh" ? "EN" : "中文"}
            </button>
            <button className="btn quiet sm" style={{ marginLeft: "auto" }} onClick={handleSignOut}>
              {d.signOut}
            </button>
          </div>
        </div>
      </nav>

      <main className="main-frame">
        <header className="topbar">
          <div className="topbar-title">
            <h1>{pageMeta[page].title}</h1>
            <span className="topbar-subtitle">{pageMeta[page].subtitle}</span>
          </div>
          <div className="topbar-actions">
            <button className="btn sm" onClick={loadAll} disabled={loading}>
              <IconRefresh size={13} />
              <span>{d.refresh}</span>
            </button>
          </div>
        </header>

        {page === "projects" && (
          <ProjectsView
            d={d}
            workTree={workTree}
            topology={topology}
            pools={poolCatalog?.pools ?? []}
            machines={machines}
            onReload={loadAll}
            onOpenPool={(id) => navigate("pools", id)}
            onOpenTopology={() => navigate("topology")}
            onToast={showToast}
          />
        )}
        {page === "pools" && (
          <PoolsView
            d={d}
            poolCatalog={poolCatalog}
            execCatalog={execCatalog}
            topology={topology}
            machines={machines}
            initialPoolId={jumpPoolId}
            onReload={loadAll}
            onToast={showToast}
            onOpenProviders={() => navigate("providers")}
            onOpenTopology={() => navigate("topology")}
          />
        )}
        {page === "topology" && (
          <TopologyView
            d={d}
            machines={machines}
            execCatalog={execCatalog}
            pools={poolCatalog?.pools ?? []}
            topology={topology}
            onReload={loadAll}
            onOpenPool={(id) => navigate("pools", id)}
            onToast={showToast}
          />
        )}
        {page === "sessions" && (
          <SessionsView
            d={d}
            sessions={sessions}
            pools={poolCatalog?.pools ?? []}
            topology={topology}
            defaultAgentPool={poolCatalog?.default_slots?.agent}
            onReload={loadAll}
            onToast={showToast}
          />
        )}
        {page === "providers" && (
          <ChannelsView
            d={d}
            execCatalog={execCatalog}
            managedView={managedView}
            topology={topology}
            onReload={loadAll}
            onToast={showToast}
          />
        )}
      </main>

      {toast && <div className={`toast${toast.error ? " error" : ""}`}>{toast.msg}</div>}
    </div>
  );
}
