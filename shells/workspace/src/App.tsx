import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { AuthError, clearToken, connectLive, getToken, loadBlock, loadWorkspace, PREFIX, runAction, saveLayout, setToken, type Loaded } from "./api";
import { enabledBlocks, moveBlock, resolveBlocks, toggleBlock, toggleTab, visibleTabs } from "./layout";
import { formatNav, parseNav, type Nav } from "./router";
import { BlockRenderer, type Ctx } from "./sdui/Renderer";
import type { Action, BlockRef, BlockView, Layout } from "./types";

const BUILTIN = "/?shell=builtin";
const currentNav = (): Nav => (location.pathname.includes("/w/") ? parseNav(location.pathname) : location.hash ? parseNav(location.hash) : { route: "home" });

export function App() {
  const [authed, setAuthed] = useState(!!getToken());
  const [data, setData] = useState<Loaded | null>(null);
  const [layout, setLayout] = useState<Layout | null>(null);
  const [err, setErr] = useState("");
  const [nav, setNav] = useState<Nav>(currentNav);
  const [composer, setComposer] = useState(false);
  const [sheet, setSheet] = useState<string | null>(null);
  const [confirm, setConfirm] = useState<{ msg: string; run: () => void } | null>(null);
  const [toast, setToast] = useState("");
  const [versions, setVersions] = useState<Record<string, number>>({});
  const [local, setLocal] = useState<Record<string, unknown>>({});

  const go = useCallback((n: Nav) => { location.hash = formatNav(n); setNav(n); }, []);
  useEffect(() => {
    const f = () => setNav(currentNav());
    window.addEventListener("hashchange", f); window.addEventListener("popstate", f);
    (window as unknown as Record<string, unknown>).__PERSONA_SHELL_NAV__ = (r: string | Nav) => go(typeof r === "string" ? parseNav(r) : r);
    return () => { window.removeEventListener("hashchange", f); window.removeEventListener("popstate", f); };
  }, [go]);

  useEffect(() => {
    if (!authed) return;
    loadWorkspace().then((d) => { setData(d); setLayout(d.layout); setErr(""); }).catch((e) => { if (e instanceof AuthError) { clearToken(); setAuthed(false); } else setErr(String(e.message || e)); });
  }, [authed]);

  const tabs = useMemo(() => (data && layout ? visibleTabs(data.manifest, layout) : []), [data, layout]);
  const activeTab = tabs.find((t) => t.route === nav.route) ?? (data?.manifest.routes[nav.route] ? undefined : tabs[0]);
  const routeId = data?.manifest.routes[nav.route] ? nav.route : activeTab?.route ?? "home";
  const blocks = useMemo(() => (data && layout ? enabledBlocks(data.manifest, layout, routeId) : []), [data, layout, routeId]);

  // Deep link /w/tree/<nodeId> opens that node's detail sheet.
  useEffect(() => { if (nav.route === "tree" && nav.param) setSheet(`${PREFIX}/ui/node/${encodeURIComponent(nav.param)}`); }, [nav]);

  const bump = useCallback((ids: string[]) => setVersions((v) => { const n = { ...v }; for (const i of ids) n[i] = (n[i] || 0) + 1; return n; }), []);
  const blocksRef = useRef(blocks); blocksRef.current = blocks;
  useEffect(() => {
    if (!authed) return;
    let timer: number | undefined; const pending = new Set<string>();
    const close = connectLive((topic) => {
      for (const b of blocksRef.current) if (b.topics?.includes(topic)) pending.add(b.id);
      if (pending.size) { clearTimeout(timer); timer = window.setTimeout(() => { bump([...pending]); pending.clear(); }, 300); }
    });
    return () => { clearTimeout(timer); close(); };
  }, [authed, bump]);

  const say = (m: string) => { setToast(m); window.setTimeout(() => setToast(""), 2500); };
  const execute = useCallback(async (a: Extract<Action, { kind: "http" }>, form?: Record<string, unknown>) => {
    try {
      const body = a.body !== undefined || form ? { ...(a.body as object | undefined), ...form } : undefined;
      say(await runAction(a.url, a.method || "POST", body, !!data?.demo));
      bump(a.refresh?.length ? a.refresh : blocksRef.current.map((b) => b.id));
    } catch (e) { say(`Failed: ${(e as Error).message}`); }
  }, [data, bump]);

  const onAction = useCallback((a: Action, form?: Record<string, unknown>) => {
    switch (a.kind) {
      case "open_route": go(parseNav(a.route)); setSheet(null); break;
      case "open_session": location.href = `/?shell=builtin&session=${encodeURIComponent(a.session_id)}`; break;
      case "open_web": if (/^(https?:)?\/\//.test(a.url) || a.url.startsWith("/")) window.open(a.url, "_blank", "noopener,noreferrer"); break;
      case "open_sheet": setSheet(a.source); break;
      case "http":
        if (a.confirm || a.destructive) setConfirm({ msg: a.confirm || "Are you sure?", run: () => { setConfirm(null); void execute(a, form); } });
        else void execute(a, form);
    }
  }, [go, execute]);
  const ctx: Ctx = useMemo(() => ({ onAction, state: local, setState: (k, v) => setLocal((s) => ({ ...s, [k]: v })) }), [onAction, local]);

  if (!authed) return <SignIn onDone={() => setAuthed(true)} />;
  if (!data || !layout) return <div className="center">{err ? <><p>{err}</p><a className="btn" href={BUILTIN}>Builtin UI</a></> : <p className="muted">Loading…</p>}</div>;

  const save = async (l: Layout) => { setLayout(l); if (!(await saveLayout(l, data.demo))) say("Saved locally; server unavailable"); };
  const title = data.manifest.routes[routeId]?.title ?? routeId;

  return (
    <div className="app">
      <nav className="rail" aria-label="Workspace">
        <div className="brand">Persona</div>
        {tabs.map((t) => <TabBtn key={t.id} t={t} on={t.route === routeId} go={() => go({ route: t.route })} />)}
        <div className="grow" />
        <a className="rail-link" href={BUILTIN}>Builtin UI</a>
      </nav>
      <main className="main">
        <header className="top">
          <h1>{title}</h1>
          {data.demo && <span className="pill">Preview</span>}
          <div className="grow" />
          <button className="btn sm" onClick={() => setComposer(true)}>Customize</button>
          <a className="btn sm" href={BUILTIN}>Builtin UI</a>
        </header>
        <div className="blocks">
          {blocks.length === 0 && <div className="empty"><b>Nothing here</b><p className="muted">Use Customize to turn blocks on.</p></div>}
          {blocks.map((b) => <Block key={b.id} b={b} v={versions[b.id] || 0} demo={data.demo} ctx={ctx} />)}
        </div>
      </main>
      <nav className="tabbar" aria-label="Tabs">{tabs.map((t) => <TabBtn key={t.id} t={t} on={t.route === routeId} go={() => go({ route: t.route })} />)}
        <a className="tab" href={BUILTIN}><i>⤺</i><span>Builtin</span></a></nav>
      {composer && <Composer data={data} layout={layout} routeId={routeId} onChange={save} onClose={() => setComposer(false)} />}
      {sheet && <Sheet source={sheet} demo={data.demo} ctx={ctx} onClose={() => { setSheet(null); if (nav.param) go({ route: nav.route }); }} />}
      {confirm && <div className="modal-bg" role="dialog" aria-modal="true"><div className="dialog"><p>{confirm.msg}</p><div className="row-line"><button className="btn" onClick={() => setConfirm(null)}>Cancel</button><button className="btn primary" onClick={confirm.run}>Confirm</button></div></div></div>}
      {toast && <div className="toast" role="status">{toast}</div>}
    </div>
  );
}

function TabBtn({ t, on, go }: { t: { title: string; icon?: string }; on: boolean; go: () => void }) {
  return <button className={`tab${on ? " on" : ""}`} aria-current={on ? "page" : undefined} onClick={go}><i>{t.icon || "•"}</i><span>{t.title}</span></button>;
}

function Block({ b, v, demo, ctx }: { b: BlockRef; v: number; demo: boolean; ctx: Ctx }) {
  const [view, setView] = useState<BlockView | null>(null);
  const [err, setErr] = useState("");
  useEffect(() => {
    let live = true;
    loadBlock(b.source, demo).then((x) => { if (live) { setView(x); setErr(""); } }).catch((e) => { if (live) setErr(String(e.message || e)); });
    return () => { live = false; };
  }, [b.source, demo, v]);
  return (
    <article className="card">
      <header className="card-h"><h3>{view?.title || b.title || b.id}</h3></header>
      {err && <p className="err">Could not load ({err}) <button className="btn sm" onClick={() => setErr("")}>Dismiss</button></p>}
      {!view && !err && <p className="muted">Loading…</p>}
      {view && <BlockRenderer view={view} ctx={ctx} />}
    </article>
  );
}

function Sheet({ source, demo, ctx, onClose }: { source: string; demo: boolean; ctx: Ctx; onClose: () => void }) {
  const [view, setView] = useState<BlockView | null>(null);
  const [err, setErr] = useState("");
  useEffect(() => { loadBlock(source, demo).then(setView).catch((e) => setErr(String(e.message || e))); }, [source, demo]);
  return (
    <div className="modal-bg" onClick={onClose}>
      <div className="sheet" role="dialog" aria-modal="true" onClick={(e) => e.stopPropagation()}>
        <header className="card-h"><h3>{view?.title || "Details"}</h3><button className="btn sm" onClick={onClose}>Close</button></header>
        {err && <p className="err">{err}</p>}
        {!view && !err && <p className="muted">Loading…</p>}
        {view && <BlockRenderer view={view} ctx={ctx} />}
      </div>
    </div>
  );
}

function Composer({ data, layout, routeId, onChange, onClose }: { data: Loaded; layout: Layout; routeId: string; onChange: (l: Layout) => void; onClose: () => void }) {
  const m = data.manifest;
  const list = resolveBlocks(m, layout, routeId);
  const tabs = m.tabs;
  const shown = new Set(visibleTabs(m, layout).map((t) => t.id));
  return (
    <div className="modal-bg" onClick={onClose}>
      <div className="sheet" role="dialog" aria-modal="true" aria-label="Customize" onClick={(e) => e.stopPropagation()}>
        <header className="card-h"><h3>Customize</h3><button className="btn sm primary" onClick={onClose}>Done</button></header>
        <h4 className="sec-title">Tabs</h4>
        {tabs.map((t) => <label key={t.id} className="switch"><span>{t.title}</span><input type="checkbox" role="switch" checked={shown.has(t.id)} onChange={() => onChange(toggleTab(m, layout, t.id))} /></label>)}
        <h4 className="sec-title">Blocks on “{m.routes[routeId]?.title ?? routeId}”</h4>
        {list.map((b, i) => (
          <div key={b.id} className="row">
            <label className="switch grow"><span>{b.title || b.id}</span><input type="checkbox" role="switch" checked={b.enabled} onChange={() => onChange(toggleBlock(m, layout, routeId, b.id))} /></label>
            <button className="btn sm" aria-label="Move up" disabled={i === 0} onClick={() => onChange(moveBlock(m, layout, routeId, b.id, -1))}>↑</button>
            <button className="btn sm" aria-label="Move down" disabled={i === list.length - 1} onClick={() => onChange(moveBlock(m, layout, routeId, b.id, 1))}>↓</button>
          </div>
        ))}
      </div>
    </div>
  );
}

function SignIn({ onDone }: { onDone: () => void }) {
  const [t, setT] = useState("");
  return (
    <div className="center">
      <form className="card signin" onSubmit={(e) => { e.preventDefault(); if (t.trim()) { setToken(t); onDone(); } }}>
        <h2>Sign in to Persona</h2>
        <p className="muted">Paste your access token to open the workspace.</p>
        <input type="password" autoComplete="off" value={t} onChange={(e) => setT(e.target.value)} placeholder="Access token" aria-label="Access token" />
        <button className="btn primary" type="submit">Continue</button>
        <a className="btn" href={BUILTIN}>Open Builtin UI</a>
      </form>
    </div>
  );
}
