// The /roles page: the global roles, and a switcher to read the role hierarchy of any other scope.
import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { IconButton } from "../../ui/atoms";
import { Segmented } from "../../views/assistant/parts";
import { listRoles, type RoleRecord } from "./api";
import { ScopeRolesPanel } from "./ScopeRolesPanel";

const GLOBAL = { kind: "global", id: "global" };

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

export function RolesPage({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  const [all, setAll] = useState<RoleRecord[]>([]);
  const [scope, setScope] = useState(`${GLOBAL.kind}:${GLOBAL.id}`);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    try {
      setAll(await listRoles());
      setError("");
    } catch (err) {
      setError(errorText(err));
    }
  }, []);
  useEffect(() => { void load(); }, [load]);

  const scopes = useMemo(() => scopesOf(all), [all]);
  const current = scopes.find((s) => s.key === scope) ?? scopes[0]!;
  const scopeName = (s: ScopeChoice) => (s.kind === GLOBAL.kind ? t("roles.scope_global") : s.id);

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
          <p className="text-tree-row text-ink-3">{t("roles.page_hint")}</p>
          {error && <p role="alert" className="text-tree-row text-red">{t("roles.load_failed", { error })}</p>}
          {scopes.length > 1 && (
            <div className="space-y-1" data-roles-scope-switcher>
              <span className="block text-label font-medium text-ink-2">{t("roles.scope_label")}</span>
              <Segmented label={t("roles.scope_label")} value={current.key} onChange={setScope} wrap
                options={scopes.map((s) => ({ v: s.key, label: scopeName(s) }))} />
            </div>
          )}
          <ScopeRolesPanel key={current.key} scopeKind={current.kind} scopeID={current.id} title={scopeName(current)} onChanged={() => void load()} />
        </div>
      </div>
    </div>
  );
}
