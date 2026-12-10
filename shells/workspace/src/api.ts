import type { BlockView, Layout, Manifest } from "./types";
import { DEMO_MANIFEST, demoBlock } from "./demo";
import { parseLayout } from "./layout";

export const TOKEN_KEY = "persona.token";
export const PREFIX = "/api/v1/cap-workspace";
export class AuthError extends Error {}

export const getToken = () => { try { return localStorage.getItem(TOKEN_KEY) || ""; } catch { return ""; } };
export const setToken = (t: string) => localStorage.setItem(TOKEN_KEY, t.trim());
export const clearToken = () => localStorage.removeItem(TOKEN_KEY);

export async function hubFetch(url: string, init: RequestInit = {}): Promise<Response> {
  const headers = new Headers(init.headers);
  const t = getToken();
  if (t) headers.set("Authorization", `Bearer ${t}`);
  if (init.body && !headers.has("Content-Type")) headers.set("Content-Type", "application/json");
  const res = await fetch(url, { ...init, headers });
  if (res.status === 401) throw new AuthError("unauthorized");
  return res;
}

/** Only same-origin hub paths are fetched by the renderer. */
export function safeSource(src: string): string | null {
  return src.startsWith("/api/v1/cap-workspace/") && !src.includes("..") ? src : null;
}

/** Normalize either capbridge's wire manifest ({ key, path, routes: Record<string, Block[]> }) or the internal Manifest shape. */
export function normalizeManifest(raw: unknown): Manifest | null {
  if (!raw || typeof raw !== "object") return null;
  const o = raw as Record<string, unknown>;
  if (!Array.isArray(o.tabs) || !o.routes || typeof o.routes !== "object") return null;
  const tabs = o.tabs.flatMap((t) => {
    if (!t || typeof t !== "object") return [];
    const r = t as Record<string, unknown>;
    const id = typeof r.id === "string" ? r.id : typeof r.key === "string" ? r.key : "";
    if (!id) return [];
    const path = typeof r.path === "string" ? r.path.replace(/^\/w\//, "") : "";
    const route = typeof r.route === "string" ? r.route : path || id;
    return [{
      id,
      title: typeof r.title === "string" ? r.title : id,
      route,
      icon: typeof r.icon === "string" ? r.icon : undefined,
      enabled: typeof r.enabled === "boolean" ? r.enabled : true,
    }];
  });
  const routes: Manifest["routes"] = {};
  for (const [routeId, val] of Object.entries(o.routes as Record<string, unknown>)) {
    const rawBlocks = Array.isArray(val) ? val : (val && typeof val === "object" && Array.isArray((val as Record<string, unknown>).blocks) ? (val as Record<string, unknown>).blocks as unknown[] : []);
    const blocks = rawBlocks.flatMap((b) => {
      if (!b || typeof b !== "object") return [];
      const r = b as Record<string, unknown>;
      const id = typeof r.id === "string" ? r.id : typeof r.key === "string" ? r.key : "";
      const source = typeof r.source === "string" ? r.source : "";
      if (!id || !source) return [];
      return [{
        id,
        title: typeof r.title === "string" ? r.title : id,
        source,
        topics: Array.isArray(r.topics) ? r.topics.filter((x): x is string => typeof x === "string") : undefined,
        enabled: typeof r.enabled === "boolean" ? r.enabled : true,
      }];
    });
    const title = !Array.isArray(val) && val && typeof val === "object" && typeof (val as Record<string, unknown>).title === "string"
      ? (val as Record<string, unknown>).title as string
      : undefined;
    routes[routeId] = { title, blocks };
  }
  return { version: typeof o.version === "number" ? o.version : 1, tabs, routes };
}

export interface Loaded { manifest: Manifest; demo: boolean; layout: Layout; components: unknown }

export async function loadWorkspace(): Promise<Loaded> {
  let components: unknown = null;
  try { const r = await hubFetch("/api/v1/components"); if (r.ok) components = await r.json(); } catch (e) { if (e instanceof AuthError) throw e; }
  let manifest: Manifest = DEMO_MANIFEST, demo = true, layout = parseLayout(null);
  try {
    const r = await hubFetch(`${PREFIX}/manifest`);
    if (r.ok) { const m = normalizeManifest(await r.json()); if (m && m.tabs.length > 0) { manifest = m; demo = false; } }
  } catch (e) { if (e instanceof AuthError) throw e; }
  try { layout = parseLayout(JSON.parse(localStorage.getItem("persona.workspace.layout") || "null")); } catch { /* ignore */ }
  return { manifest, demo, layout, components };
}

export async function saveLayout(layout: Layout, demo: boolean): Promise<boolean> {
  localStorage.setItem("persona.workspace.layout", JSON.stringify(layout));
  if (demo) return true;
  const wireBody = {
    version: 1,
    tabs: Object.entries(layout.tabs).map(([key, enabled], i) => ({ key, enabled, order: (i + 1) * 10 })),
    routes: Object.fromEntries(
      Object.entries(layout.blocks).map(([route, list]) => [
        route,
        list.map((b, i) => ({ key: b.id, enabled: b.enabled, order: (i + 1) * 10 })),
      ]),
    ),
  };
  try { return (await hubFetch(`${PREFIX}/layout`, { method: "PUT", body: JSON.stringify(wireBody) })).ok; } catch { return false; }
}

export async function loadBlock(source: string, demo: boolean): Promise<BlockView> {
  const src = safeSource(source);
  if (!src) throw new Error("blocked source");
  if (demo) { const d = demoBlock(src); if (d) return d; }
  const r = await hubFetch(src);
  if (!r.ok) throw new Error(`HTTP ${r.status}`);
  return (await r.json()) as BlockView;
}

export async function runAction(url: string, method: string, body: unknown, demo: boolean): Promise<string> {
  const src = safeSource(url);
  if (!src) throw new Error("blocked action");
  if (demo) return "Demo mode: action simulated";
  const r = await hubFetch(src, { method, body: body === undefined ? undefined : JSON.stringify(body) });
  if (!r.ok) throw new Error(`HTTP ${r.status}`);
  return "Done";
}

/** Live socket with backoff. Calls onEvent with the event topic (type/topic field). Returns a closer. */
export function connectLive(onEvent: (topic: string) => void): () => void {
  let sock: WebSocket | null = null, stop = false, delay = 1000, timer: number | undefined;
  const open = () => {
    const t = getToken();
    if (stop || !t) return;
    try {
      sock = new WebSocket(`${location.protocol === "https:" ? "wss" : "ws"}://${location.host}/api/v1/ws?token=${encodeURIComponent(t)}`);
    } catch { return; }
    sock.onopen = () => { delay = 1000; };
    sock.onmessage = (e) => { const topic = topicOf(e.data); if (topic) onEvent(topic); };
    sock.onclose = () => { if (!stop) timer = window.setTimeout(open, (delay = Math.min(delay * 2, 30000))); };
  };
  open();
  return () => { stop = true; clearTimeout(timer); sock?.close(); };
}

export function topicOf(data: unknown): string {
  try {
    const m = typeof data === "string" ? JSON.parse(data) : data;
    if (m && typeof m === "object") { const o = m as Record<string, unknown>; const t = o.topic ?? o.type ?? o.event; return typeof t === "string" ? t : ""; }
  } catch { /* not json */ }
  return "";
}
