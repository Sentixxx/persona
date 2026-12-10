import type { BlockView, Layout, Manifest } from "./types";
import { DEMO_MANIFEST, demoBlock } from "./demo";
import { DEMO_LAYOUT_KEY, LAYOUT_KEY, normalizeLayout, parseLayout } from "./layout";
import { normalizeBlockView } from "./sdui/normalize";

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

const UI_PREFIX = `${PREFIX}/ui/`;
const ACTION_PREFIX = `${PREFIX}/actions/`;
const pageOrigin = () => (typeof location !== "undefined" ? location.origin : "http://localhost");

/**
 * Validate a Hub-provided URL before fetching it. Returns the canonical same-origin `path?query`
 * (fragment dropped) or null. Rejects other origins, protocol-relative URLs, backslashes, and any
 * dot-segment or empty segment, including percent-encoded ones, then requires the canonical
 * path to sit under the block (`ui`) or action (`actions`) prefix.
 */
export function safeSource(src: string, kind: "ui" | "actions" = "ui", origin: string = pageOrigin()): string | null {
  if (typeof src !== "string" || !src.startsWith("/") || src.startsWith("//") || src.includes("\\")) return null;
  let u: URL;
  try { u = new URL(src, origin); } catch { return null; }
  if (u.origin !== origin) return null;
  let decoded: string;
  try { decoded = decodeURIComponent(u.pathname); } catch { return null; }
  if (decoded.includes("..") || decoded.includes("//") || decoded.includes("\\") || u.pathname.includes("//")) return null;
  if (!u.pathname.startsWith(kind === "ui" ? UI_PREFIX : ACTION_PREFIX)) return null;
  return u.pathname + u.search;
}

/** open_web targets: https, or a same-origin path. Never javascript:, data:, or protocol-relative URLs. */
export function safeWebUrl(url: string, origin: string = pageOrigin()): string | null {
  if (typeof url !== "string" || url.startsWith("//") || url.includes("\\")) return null;
  let u: URL;
  try { u = new URL(url, origin); } catch { return null; }
  if (u.origin === origin && (u.protocol === "https:" || u.protocol === "http:")) return u.href;
  return u.protocol === "https:" && /^https:\/\//i.test(url) ? u.href : null;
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
  const defaultTab = typeof o.default_tab === "string" && tabs.some((t) => t.id === o.default_tab) ? o.default_tab : undefined;
  return {
    version: typeof o.version === "number" ? o.version : 1,
    revision: typeof o.revision === "number" ? o.revision : undefined,
    default_tab: defaultTab, tabs, routes,
  };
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
  try { layout = parseLayout(JSON.parse(localStorage.getItem(demo ? DEMO_LAYOUT_KEY : LAYOUT_KEY) || "null")); } catch { /* ignore */ }
  layout = normalizeLayout(manifest, layout);
  return { manifest, demo, layout, components };
}

/** Wire body for PUT /layout: the manifest tab/block order and enabled flags, guarded by the revision we last saw. */
export function layoutWireBody(manifest: Manifest, layout: Layout) {
  const clean = normalizeLayout(manifest, layout);
  const tabs = visibleOrder(manifest, clean);
  return {
    version: 1,
    ...(manifest.revision !== undefined ? { revision: manifest.revision } : {}),
    tabs,
    routes: Object.fromEntries(
      Object.entries(clean.blocks).map(([route, list]) => [route, list.map((b, i) => ({ key: b.id, enabled: b.enabled, order: (i + 1) * 10 }))]),
    ),
  };
}

function visibleOrder(manifest: Manifest, layout: Layout) {
  return manifest.tabs.map((t, i) => ({
    key: t.id,
    enabled: t.id === manifest.default_tab ? true : layout.tabs[t.id] ?? t.enabled !== false,
    order: (i + 1) * 10,
  }));
}

export type SaveResult = { ok: true; manifest?: Manifest } | { ok: false; reason: "invalid" | "conflict" | "offline" };

/**
 * Persist the layout. Demo mode stores locally only. Live mode PUTs to the Hub first and only
 * stores the local override once the Hub accepted it (200), reconciling to the canonical manifest it returns.
 * A 400/409 or network failure leaves the stored layout untouched so an invalid override is never persisted.
 */
export async function saveLayout(manifest: Manifest, layout: Layout, demo: boolean): Promise<SaveResult> {
  const clean = normalizeLayout(manifest, layout);
  if (demo) { storeLayout(clean, true); return { ok: true }; }
  try {
    const res = await hubFetch(`${PREFIX}/layout`, { method: "PUT", body: JSON.stringify(layoutWireBody(manifest, clean)) });
    if (res.status === 200) {
      const canonical = normalizeManifest(await res.json());
      if (canonical) { clearLayout(false); return { ok: true, manifest: canonical }; }
      storeLayout(clean, false);
      return { ok: true };
    }
    return { ok: false, reason: res.status === 409 ? "conflict" : res.status === 400 ? "invalid" : "offline" };
  } catch (e) {
    if (e instanceof AuthError) throw e;
    return { ok: false, reason: "offline" };
  }
}

const storeLayout = (l: Layout, demo: boolean) => { try { localStorage.setItem(demo ? DEMO_LAYOUT_KEY : LAYOUT_KEY, JSON.stringify(l)); } catch { /* storage unavailable */ } };
const clearLayout = (demo: boolean) => { try { localStorage.removeItem(demo ? DEMO_LAYOUT_KEY : LAYOUT_KEY); } catch { /* storage unavailable */ } };

export async function loadBlock(source: string, demo: boolean): Promise<BlockView> {
  const src = safeSource(source.split("#")[0], "ui");
  if (!src) throw new Error("blocked source");
  if (demo) { const d = demoBlock(src); if (d) return d; }
  const r = await hubFetch(src, { method: "GET" });
  if (!r.ok) throw new Error(`HTTP ${r.status}`);
  return normalizeBlockView(await r.json());
}

/** Choices a block publishes for an action picker; `source` is `<block path>#<options key>`. */
export async function loadOptions(source: string, demo: boolean): Promise<{ value: string; label: string }[]> {
  const [path, key = ""] = source.split("#");
  return (await loadBlock(path, demo)).options?.[key] ?? [];
}

export async function runAction(url: string, method: string, body: unknown, demo: boolean): Promise<string> {
  const src = safeSource(url, "actions");
  if (!src || method.toUpperCase() !== "POST") throw new Error("blocked action");
  if (demo) return "Demo mode: action simulated";
  const r = await hubFetch(src, { method: "POST", body: body === undefined ? undefined : JSON.stringify(body) });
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
