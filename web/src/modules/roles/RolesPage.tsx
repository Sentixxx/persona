// The /roles page: the global roles, and a compact scope picker to read the role hierarchy of any project scope.
import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { listProjects, type ProjectRecord } from "../../lib/projects";
import { shortSessionId } from "../../lib/session-tree-labels";
import { IconButton } from "../../ui/atoms";
import { inputClass } from "../../views/assistant/parts";
import { listRoles, type RoleRecord } from "./api";
import { ScopeRolesPanel } from "./ScopeRolesPanel";

const GLOBAL = { kind: "global", id: "global" };
const OPAQUE_SCOPE_RE = /^lead_|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/i;

interface ScopeChoice {
  key: string;
  kind: string;
  id: string;
}

export function scopesOf(records: readonly RoleRecord[]): ScopeChoice[] {
  const seen = new Map<string, ScopeChoice>([[`${GLOBAL.kind}:${GLOBAL.id}`, { key: `${GLOBAL.kind}:${GLOBAL.id}`, ...GLOBAL }]]);
  for (const r of records) {
    if (r.spec.status === "archived") continue;
    const key = `${r.spec.scope_kind}:${r.spec.scope_id}`;
    if (!seen.has(key)) seen.set(key, { key, kind: r.spec.scope_kind, id: r.spec.scope_id });
  }
  return [...seen.values()];
}

export function resolveScopeLabel(
  choice: ScopeChoice,
  projectsById: ReadonlyMap<string, ProjectRecord>,
  records: readonly RoleRecord[],
): string {
  if (choice.kind === GLOBAL.kind) return t("roles.scope_global");
  if (choice.kind === "project") {
    const project = projectsById.get(choice.id);
    if (project?.name?.trim()) return project.name.trim();
    const mgr = records.find(
      (r) => r.spec.scope_kind === "project" && r.spec.scope_id === choice.id && (r.spec.locked_root || r.spec.slug === "manager"),
    );
    const derived = mgr?.spec.name?.replace(/\s+Manager$/i, "").trim();
    if (derived) return derived;
  }
  if (OPAQUE_SCOPE_RE.test(choice.id)) {
    return shortSessionId(choice.id);
  }
  return choice.id;
}

export function RolesPage({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  const [all, setAll] = useState<RoleRecord[]>([]);
  const [projects, setProjects] = useState<ProjectRecord[]>([]);
  const [scope, setScope] = useState(`${GLOBAL.kind}:${GLOBAL.id}`);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    try {
      const [rolesList, projectList] = await Promise.all([
        listRoles(),
        listProjects().catch(() => [] as ProjectRecord[]),
      ]);
      setAll(rolesList);
      setProjects(projectList);
      setError("");
    } catch (err) {
      setError(errorText(err));
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  const projectsById = useMemo(() => new Map(projects.map((p) => [p.id, p])), [projects]);
  const scopes = useMemo(() => scopesOf(all), [all]);
  const current = scopes.find((s) => s.key === scope) ?? scopes[0]!;
  const scopeName = useCallback(
    (s: ScopeChoice) => resolveScopeLabel(s, projectsById, all),
    [projectsById, all],
  );

  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <header className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-line px-3 sm:px-5">
        <div className="flex min-w-0 items-center gap-2">
          <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
          <h1 className="truncate text-card-title font-semibold text-ink">{t("roles.title")}</h1>
        </div>
      </header>
      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div className="mx-auto max-w-[820px] space-y-4 px-4 py-6 sm:px-6">
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-tree-row text-ink-3">{t("roles.page_hint")}</p>
            {scopes.length > 1 && (
              <label className="flex items-center gap-2" data-roles-scope-switcher>
                <span className="shrink-0 text-label font-medium text-ink-2">{t("roles.scope_label")}</span>
                <select
                  aria-label={t("roles.scope_label")}
                  value={current.key}
                  onChange={(e) => setScope(e.target.value)}
                  className={`${inputClass} w-auto min-w-[160px] max-w-[260px]`}
                >
                  {scopes.map((s) => (
                    <option key={s.key} value={s.key}>
                      {scopeName(s)}
                    </option>
                  ))}
                </select>
              </label>
            )}
          </div>
          {error && <p role="alert" className="text-tree-row text-red">{t("roles.load_failed", { error })}</p>}
          <ScopeRolesPanel key={current.key} scopeKind={current.kind} scopeID={current.id} title={scopeName(current)} onChanged={() => void load()} />
        </div>
      </div>
    </div>
  );
}
