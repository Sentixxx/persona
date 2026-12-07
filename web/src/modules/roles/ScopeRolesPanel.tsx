// The roles of one scope and who reports to whom. The Roles page draws it for a scope the
// user picks; a project's detail page draws it through the Project Detail slot.
import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { conversationPage } from "../../lib/conversation-page";
import { navigate } from "../../lib/router";
import { Button, Dialog, Loading, Pill, toast } from "../../ui/atoms";
import { ListError } from "../../ui/ListError";
import { Empty, Tag } from "../../views/assistant/parts";
import { deleteRole, listRoles, openRole, roleErrorText, type RoleRecord } from "./api";
import { layoutRoles } from "./hierarchy";
import { archetypeLabel, RoleFormDialog } from "./RoleFormDialog";

function stateTone(state: string): "green" | "orange" | undefined {
  switch (state) {
    case "running": return "green";
    case "offline": return "orange";
    default: return undefined;
  }
}

function stateLabel(state: string): string {
  switch (state) {
    case "running": return t("roles.state_running");
    case "hibernated": return t("roles.state_hibernated");
    case "not_started": return t("roles.state_not_started");
    case "offline": return t("roles.state_offline");
    default: return state;
  }
}

function RoleRowView({
  record,
  depth,
  reportsToName,
  busy,
  onOpen,
  onEdit,
  onArchive,
}: {
  record: RoleRecord;
  depth: number;
  reportsToName?: string;
  busy: boolean;
  onOpen: () => void;
  onEdit: () => void;
  onArchive: () => void;
}) {
  const { spec } = record;
  const state = record.runtime_state || "not_started";
  return (
    <li data-role-row={spec.slug} data-role-depth={depth} data-role-state={state}
      className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 py-2.5" style={{ paddingLeft: depth * 20 }}>
      <div className="min-w-0 space-y-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="break-words text-meta font-medium text-ink" data-role-name>{spec.name}</span>
          <span className="text-submeta text-ink-3" data-role-slug>{spec.slug}</span>
          {spec.archetype && <Tag tone="accent">{archetypeLabel(spec.archetype)}</Tag>}
          <Pill>{spec.residency === "resident" ? t("roles.residency_resident") : t("roles.residency_on_demand")}</Pill>
          <Pill tone={stateTone(state)}>{stateLabel(state)}</Pill>
          {spec.locked_root && <Tag>{t("roles.locked_root")}</Tag>}
        </div>
        {reportsToName && <p className="text-label text-ink-3" data-role-reports-to>{t("roles.reports_to_label")}: {reportsToName}</p>}
      </div>
      <div className="flex flex-wrap items-center gap-2">
        <Button size="sm" tone="secondary" icon="arrowUpRight" busy={busy} testId={`role-open-${spec.slug}`} onClick={onOpen}>{t("roles.open_button")}</Button>
        <Button size="sm" tone="quiet" testId={`role-edit-${spec.slug}`} onClick={onEdit}>{t("roles.edit_button")}</Button>
        <Button size="sm" tone="quiet" disabled={spec.locked_root} title={spec.locked_root ? t("roles.archive_locked") : undefined}
          testId={`role-archive-${spec.slug}`} onClick={onArchive}>{t("roles.archive_button")}</Button>
      </div>
    </li>
  );
}

export function ScopeRolesPanel({
  scopeKind,
  scopeID,
  title,
  rootAnchor,
  manager,
  onChanged,
}: {
  scopeKind: string;
  scopeID: string;
  title?: string;
  /** A name for what the scope's root role hangs from (the project), shown under the title. */
  rootAnchor?: string;
  /** The non-default manager whose roles these are; kept on every request and on the Open link. */
  manager?: string;
  /** Called after a role was added, changed or archived. */
  onChanged?: () => void;
}) {
  const [records, setRecords] = useState<RoleRecord[] | null>(null);
  const [error, setError] = useState("");
  const [editing, setEditing] = useState<RoleRecord | null>(null);
  const [adding, setAdding] = useState(false);
  const [archiving, setArchiving] = useState<RoleRecord | null>(null);
  const [opening, setOpening] = useState("");
  const [archiveBusy, setArchiveBusy] = useState(false);

  const load = useCallback(async () => {
    setError("");
    try {
      setRecords(await listRoles(scopeID, scopeKind, manager));
    } catch (err) {
      setError(roleErrorText(err));
    }
  }, [scopeID, scopeKind, manager]);

  useEffect(() => {
    setRecords(null);
    void load();
  }, [load]);

  const layout = useMemo(() => layoutRoles(records ?? []), [records]);
  const names = useMemo(() => new Map((records ?? []).map((r) => [r.id, r.spec.name])), [records]);
  const root = layout.tree.find((row) => row.depth === 0);
  const changed = () => {
    void load();
    onChanged?.();
  };

  const open = async (record: RoleRecord) => {
    if (opening) return;
    setOpening(record.id);
    try {
      const opened = await openRole(record.spec.scope_id, record.spec.slug, manager);
      if (opened.bound_session_id) {
        navigate(conversationPage(opened.bound_session_id, opened.bound_machine_id, manager, undefined, true));
      } else {
        toast(t("roles.opened_toast", { name: record.spec.name }), "ok");
        void load();
      }
    } catch (err) {
      toast(roleErrorText(err), "error");
    } finally {
      setOpening("");
    }
  };

  const archive = async () => {
    if (!archiving || archiveBusy) return;
    setArchiveBusy(true);
    try {
      await deleteRole(archiving.spec.scope_id, archiving.spec.slug, manager);
      toast(t("roles.archived_toast", { name: archiving.spec.name }), "ok");
      setArchiving(null);
      changed();
    } catch (err) {
      toast(roleErrorText(err), "error");
    } finally {
      setArchiveBusy(false);
    }
  };

  const draw = (record: RoleRecord, depth: number) => (
    <RoleRowView key={record.id} record={record} depth={depth} busy={opening === record.id}
      reportsToName={record.spec.reports_to ? names.get(record.spec.reports_to) : undefined}
      onOpen={() => void open(record)} onEdit={() => setEditing(record)} onArchive={() => setArchiving(record)} />
  );

  return (
    <section aria-label={title ?? t("roles.panel_title")} data-roles-panel={`${scopeKind}:${scopeID}`}
      className="space-y-3 rounded-card bg-surface p-4 shadow-card sm:p-5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <h2 className="text-label font-medium text-ink-3">{title ?? t("roles.panel_title")}</h2>
          {rootAnchor && <p className="text-label text-ink-3">{t("roles.anchor_caption", { anchor: rootAnchor })}</p>}
        </div>
        <Button size="sm" tone="secondary" icon="plus" testId="role-add" onClick={() => setAdding(true)}>{t("roles.add_button")}</Button>
      </div>

      {error && !records ? (
        <ListError text={t("roles.load_failed", { error })} onRetry={() => void load()} />
      ) : records === null ? (
        <div className="py-6"><Loading /></div>
      ) : layout.tree.length + layout.unattached.length === 0 ? (
        <Empty icon="users" title={t("roles.empty_title")}>{t("roles.empty_body")}</Empty>
      ) : (
        <>
          {layout.tree.length > 0 && <ul className="divide-y divide-line" data-roles-tree>{layout.tree.map((row) => draw(row.record, row.depth))}</ul>}
          {layout.unattached.length > 0 && (
            <div className="space-y-1 border-t border-line pt-3" data-roles-unattached>
              <h3 className="text-label font-medium text-ink-3">{t("roles.unattached_section")}</h3>
              <ul className="divide-y divide-line">{layout.unattached.map((r) => draw(r, 0))}</ul>
            </div>
          )}
        </>
      )}

      {adding && (
        <RoleFormDialog scopeKind={scopeKind} scopeID={scopeID} manager={manager} roles={records ?? []} defaultReportsTo={root?.record.id}
          onClose={() => setAdding(false)} onSaved={changed} />
      )}
      {editing && (
        <RoleFormDialog scopeKind={scopeKind} scopeID={scopeID} manager={manager} roles={records ?? []} existing={editing}
          onClose={() => setEditing(null)} onSaved={changed} />
      )}
      {archiving && (
        <Dialog open onClose={() => !archiveBusy && setArchiving(null)} title={t("roles.archive_title", { name: archiving.spec.name })} width={420}
          footer={<>
            <Button tone="quiet" disabled={archiveBusy} onClick={() => setArchiving(null)}>{t("common.cancel")}</Button>
            <Button tone="danger" busy={archiveBusy} testId="role-archive-confirm" onClick={() => void archive()}>{t("roles.archive_action")}</Button>
          </>}>
          <p className="text-meta leading-relaxed text-ink-2">{t("roles.archive_body")}</p>
        </Dialog>
      )}
    </section>
  );
}
