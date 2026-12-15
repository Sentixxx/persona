// Settings › Assistant Profile is one page per domain instead of one long scroll:
// identity & memory (memory), supervision & conversation (supervision), permissions & security (security),
// and workspace & runtime (runtime). This file is the tab's URL grammar: which page an address asks for,
// and which page holds every anchor so deep links and Settings search land on the right page.

export const PERSONA_PAGES = ["memory", "supervision", "security", "runtime"] as const;
export type PersonaPage = (typeof PERSONA_PAGES)[number];

/** The query parameter that names the page: /settings?tab=persona&view=security. */
export const PERSONA_VIEW_PARAM = "view";

export function isPersonaPage(v: string | null | undefined): v is PersonaPage {
  return Boolean(v && (PERSONA_PAGES as readonly string[]).includes(v));
}

// Every place inside Settings › Assistant Profile a link or search result can name:
// a Group's data-settings-group, a Row's data-settings-row, or a legacy chapter id.
const PAGE_OF_ANCHOR: Record<string, PersonaPage> = {
  // memory: identity, memory files, memory tuning, skills
  "memory-skills": "memory",
  knows: "memory",
  "memory-dreaming": "memory",
  "standing-memory": "memory",
  skills: "memory",

  // supervision: proactive tasks, supervision, conversation behavior, session triage, context filter
  supervision: "supervision",
  "start-requested": "supervision",
  "auto-supervision-mode": "supervision",
  "main-supervises": "supervision",
  "delivery-gate": "supervision",
  "orchestration-policy": "supervision",
  "inbox-todo-forward": "supervision",
  "quiet-tasks": "supervision",
  "background-folded": "supervision",
  "context-dir-filter": "supervision",
  "follow-up-behavior": "supervision",
  "relay-replies": "supervision",
  "recent-task-chats": "supervision",
  "next-suggestions": "supervision",
  triage: "supervision",
  "triage-decide": "supervision",
  "triage-auto-continue": "supervision",
  "triage-wake": "supervision",
  "triage-tool-loop": "supervision",
  "triage-closeout": "supervision",
  "triage-closeout-ask": "supervision",
  "triage-reply-reminder": "supervision",

  // security: default permissions, readonly mode, approval mirror, outbound messages, standing auth, owner approval
  security: "security",
  "default-permissions": "security",
  "readonly-mode": "security",
  "approval-mirror-main": "security",
  "approval-inline-preview": "security",
  "outbound-messages": "security",
  "standing-authorizations": "security",
  "owner-reply-approval": "security",

  // runtime: workspace preference, trusted folders, workspace naming, agent lifecycle, runs-on, keepalive, CLI mode
  runtime: "runtime",
  advanced: "runtime",
  "workspace-preference": "runtime",
  "workspace-cleanup-retention": "runtime",
  "task-trust": "runtime",
  repositories: "runtime",
  "repository-mirror-defaults": "runtime",
  "workspace-naming": "runtime",
  agents: "runtime",
  "supervision-triage": "runtime",
  "runs-on": "runtime",
  "runs-on-machine": "runtime",
  "runs-on-cwd": "runtime",
  "cache-keepalive": "runtime",
  "claude-interactive": "runtime",
};

/** The page that holds `anchor`; null when unknown. */
export function personaPageOfAnchor(anchor: string): PersonaPage | null {
  return PAGE_OF_ANCHOR[anchor] ?? null;
}

/** The page an address asks for, null when it names none (the default first page is shown).
 *  A fragment anchor wins over a `view=` parameter so legacy deep links and search results land on the right page. */
export function requestedPersonaPage(search: string, hash: string): PersonaPage | null {
  const anchored = hash.startsWith("#") ? personaPageOfAnchor(hash.slice(1)) : null;
  if (anchored) return anchored;
  const view = new URLSearchParams(search).get(PERSONA_VIEW_PARAM);
  return isPersonaPage(view) ? view : null;
}

/** The page to show: the requested one when valid, else the first page (`memory`). */
export function shownPersonaPage(requested: PersonaPage | null | undefined): PersonaPage {
  return requested && isPersonaPage(requested) ? requested : PERSONA_PAGES[0];
}
