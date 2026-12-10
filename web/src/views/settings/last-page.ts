import { BASE } from "../../lib/base";
import { integrationQuery, readIntegrationsAddress } from "./integrations-route";
import { MODELS_VIEW_PARAM, requestedModelsPage } from "./models-pages";
import { PERSONA_VIEW_PARAM, requestedPersonaPage } from "./persona-pages";
import { ASSISTANT_TABS, itemIsPage, settingsAt, settingsHref, type Tab } from "./nav";

// Separate hubs served under different proxy prefixes on the same origin.
const STORAGE_KEY = `persona.settings.lastPage${BASE ? `:${BASE}` : ""}`;

export type LastSettingsPage = {
  href: string;
  tab: Tab;
  // Present for items that follow the current assistant. Null means the default was picked.
  manager?: string | null;
};

function isSourcePageState(state: string): boolean {
  try {
    // Legacy Inbox Sources uses the same query key as OAuth. Its page state is a JSON object.
    const value = JSON.parse(state) as { p?: unknown; ext?: unknown; c?: unknown } | null;
    return typeof value?.p === "string" || typeof value?.ext === "string" || typeof value?.c === "string";
  } catch {
    return false;
  }
}

/** Build an allowlisted href from a settled Settings location. The fragment only scrolls the page. */
export function sanitizeSettingsDestination(path: string, search: string, hash = "") {
  if (path !== "/settings" && path !== "/settings/") return null;
  const { tab, sub } = settingsAt(search);
  if (!tab) return null;
  const query = new URLSearchParams(search);
  const integration = readIntegrationsAddress(search)?.route;
  const view = integration?.view;
  if (view?.kind === "unavailable") return null;

  // Reopening Settings follows the current assistant. This also reduces owned links saved by older clients.
  if (integration?.scope.kind === "owned" && ASSISTANT_TABS.has(tab)) {
    return { href: settingsHref(tab, null, true), tab, followsAssistant: false };
  }
  const owner = tab === "hub" ? query.get("manager") : undefined;
  const sourcePage = tab === "sources" && view?.kind === "source" && isSourcePageState(view.state);
  const item = (itemIsPage(tab) && view?.kind !== "list") || sourcePage ? sub : null;
  const href = settingsHref(tab, item, true, owner);
  const extras = new URLSearchParams();
  // Settings › Models is pages (models-pages.ts): the page stays, named, even where only the open use (dropped above,
  // so its dialog does not reopen) or a section's anchor (not stored) said which it was.
  const modelsPage = tab === "models" ? requestedModelsPage(search, hash, sub) : null;
  if (modelsPage) extras.set(MODELS_VIEW_PARAM, modelsPage);
  const personaPage = tab === "persona" ? requestedPersonaPage(search, hash) : null;
  if (personaPage) extras.set(PERSONA_VIEW_PARAM, personaPage);
  if (integration) {
    if (query.has("filter")) extras.set("filter", integration.filter);
    if (view?.kind === "data-flow" && view.tab && query.has("flow")) extras.set("flow", view.tab);
    // Preserve a recognized alias for a legacy page shared by multiple unified views.
    if (tab !== "integrations" && query.has("integration")) {
      const hint = integrationQuery(integration, false).get("integration");
      if (hint) extras.set("integration", hint);
    }
  }
  return {
    href: extras.size ? `${href}&${extras}` : href,
    tab,
    followsAssistant: Boolean(item && ASSISTANT_TABS.has(tab)),
  };
}

export function readLastSettingsPage(): LastSettingsPage | null {
  try {
    const value: unknown = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? "null");
    if (!value || typeof value !== "object") return null;
    const { v, href, manager } = value as Record<string, unknown>;
    if (v !== 1 || typeof href !== "string") return null;
    if (manager !== undefined && manager !== null && (typeof manager !== "string" || !manager)) return null;
    // Match the literal relative path before parsing. URL normalization could accept a different path or origin.
    const parts = /^(\/settings\/?)(\?[^#]*)/.exec(href);
    if (!parts) return null;
    const destination = sanitizeSettingsDestination(parts[1]!, parts[2]!);
    if (!destination || (destination.followsAssistant && manager === undefined)) return null;
    return { href: destination.href, tab: destination.tab, manager: destination.followsAssistant ? manager : undefined };
  } catch {
    return null;
  }
}

export function lastSettingsHref(page: LastSettingsPage, picked: string | null): string {
  if (page.manager !== undefined && page.manager !== picked) return settingsHref(page.tab, null, true);
  return page.href;
}

export function writeLastSettingsPage(path: string, search: string, picked: string | null, hash = "") {
  const page = sanitizeSettingsDestination(path, search, hash);
  if (!page) return;
  try {
    const manager = page.followsAssistant ? picked : undefined;
    localStorage.setItem(STORAGE_KEY, JSON.stringify({ v: 1, href: page.href, manager }));
  } catch {
    // The current page still works when storage is unavailable.
  }
}

export function clearLastSettingsPage() {
  try {
    localStorage.removeItem(STORAGE_KEY);
  } catch {
    // The category list still works when storage is unavailable.
  }
}
