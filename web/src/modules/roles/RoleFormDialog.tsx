// Create / edit a role. Uses the Dialog and Form tokens from ui/atoms and views/assistant/parts.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { listProjectRoutingOptions } from "../../lib/projects";
import { useStore } from "../../lib/store";
import { Button, Dialog, toast } from "../../ui/atoms";
import { Field, inputClass, Segmented, textareaClass } from "../../views/assistant/parts";
import { createRole, roleErrorText, updateRole, type RoleArchetype, type RoleCapabilities, type RoleRecord, type RoleResidency, type RoleSpec, type RoleWorkspaceMode } from "./api";
import { isValidRoleSlug, reportsToChoices, slugifyRoleName } from "./hierarchy";

export const ARCHETYPES: readonly RoleArchetype[] = ["lead", "specialist", "reviewer", "worker"];
const WORKSPACES: readonly RoleWorkspaceMode[] = ["shared_ro", "isolated_worktree"];
const CAPABILITY_KEYS = ["can_spawn", "can_delegate", "allow_write", "allow_outbound"] as const;

const capabilityLabel = (key: (typeof CAPABILITY_KEYS)[number]): string => {
  switch (key) {
    case "can_spawn": return t("roles.cap_can_spawn");
    case "can_delegate": return t("roles.cap_can_delegate");
    case "allow_write": return t("roles.cap_allow_write");
    case "allow_outbound": return t("roles.cap_allow_outbound");
  }
};

const workspaceLabel = (mode: RoleWorkspaceMode): string =>
  mode === "shared_ro" ? t("roles.workspace_shared_ro") : t("roles.workspace_isolated_worktree");

export function archetypeLabel(a: string): string {
  switch (a) {
    case "lead": return t("roles.archetype_lead");
    case "specialist": return t("roles.archetype_specialist");
    case "reviewer": return t("roles.archetype_reviewer");
    case "worker": return t("roles.archetype_worker");
    default: return a;
  }
}

const EMPTY_CAPS: RoleCapabilities = { can_spawn: false, can_delegate: false, allow_write: false, allow_outbound: false, max_active_children: 0 };

export function RoleFormDialog({
  scopeKind,
  scopeID,
  manager,
  roles,
  existing,
  defaultReportsTo,
  onClose,
  onSaved,
}: {
  scopeKind: string;
  scopeID: string;
  /** The non-default manager whose roles these are. */
  manager?: string;
  /** Every role of the scope, for the Reports to choices and slug uniqueness. */
  roles: readonly RoleRecord[];
  /** When set, edits this role; otherwise creates a new one. */
  existing?: RoleRecord | null;
  /** The role a new role reports to until the user picks another (the scope's root). */
  defaultReportsTo?: string;
  onClose: () => void;
  onSaved: (record: RoleRecord) => void;
}) {
  const editing = Boolean(existing);
  const spec = existing?.spec;
  const machines = useStore((s) => s.machines);
  const [name, setName] = useState(spec?.name ?? "");
  const [slug, setSlug] = useState(spec?.slug ?? "");
  const [slugEdited, setSlugEdited] = useState(false);
  const [archetype, setArchetype] = useState<RoleArchetype>((spec?.archetype as RoleArchetype) || "specialist");
  const [residency, setResidency] = useState<RoleResidency>(spec?.residency ?? "on_demand");
  const [reportsTo, setReportsTo] = useState(spec ? (spec.reports_to ?? "") : (defaultReportsTo ?? ""));
  const [charter, setCharter] = useState(spec?.charter ?? "");
  const [poolId, setPoolId] = useState(spec?.launch_settings?.pool_id ?? "");
  const [machineId, setMachineId] = useState(spec?.launch_settings?.machine_id ?? "");
  const [cwd, setCwd] = useState(spec?.launch_settings?.cwd ?? "");
  const [workspace, setWorkspace] = useState<RoleWorkspaceMode>((spec?.workspace_mode as RoleWorkspaceMode) || "shared_ro");
  const [caps, setCaps] = useState<RoleCapabilities>(spec?.capabilities ?? EMPTY_CAPS);
  const [pools, setPools] = useState<{ id: string; name: string }[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    let active = true;
    void listProjectRoutingOptions().then((o) => {
      if (active) setPools(o.nodePools);
    });
    return () => { active = false; };
  }, []);

  const taken = useMemo(() => new Set(roles.map((r) => r.spec.slug)), [roles]);
  const choices = useMemo(() => reportsToChoices(roles, existing ?? undefined), [roles, existing]);
  // A root role hangs from an anchor, not from a role: its target stays as it is and is not editable here.
  const lockedTarget = Boolean(spec?.locked_root);
  const effectiveSlug = editing ? spec!.slug : slug;
  const slugOk = editing || isValidRoleSlug(slug);
  const slugTaken = !editing && taken.has(slug);
  const canSave = name.trim() !== "" && slugOk && !slugTaken && !busy;

  const onName = (value: string) => {
    setName(value);
    if (!editing && !slugEdited) setSlug(value.trim() ? slugifyRoleName(value, taken) : "");
  };

  const save = async () => {
    if (!canSave) return;
    setBusy(true);
    setError("");
    try {
      const launch = {
        ...spec?.launch_settings,
        pool_id: poolId || undefined,
        machine_id: machineId || undefined,
        cwd: cwd.trim() || undefined,
      };
      const hasLaunch = Object.values(launch).some(Boolean);
      const next: RoleSpec = {
        status: "active",
        ...spec,
        residency,
        scope_kind: scopeKind,
        scope_id: scopeID,
        slug: effectiveSlug,
        name: name.trim(),
        charter: charter.trim() || undefined,
        archetype,
        launch_settings: hasLaunch ? launch : undefined,
        workspace_mode: workspace,
        capabilities: caps,
        reports_to: lockedTarget ? spec?.reports_to : reportsTo || undefined,
      };
      const record = editing ? await updateRole(scopeID, effectiveSlug, next, manager, existing?.revision) : await createRole(next, manager);
      toast(t(editing ? "roles.form_saved_toast" : "roles.form_created_toast", { name: record.spec.name }), "ok");
      onSaved(record);
      onClose();
    } catch (err) {
      setError(roleErrorText(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={() => !busy && onClose()}
      title={editing ? t("roles.form_edit_title") : t("roles.form_new_title")}
      width={540}
      footer={<>
        <Button tone="quiet" onClick={onClose} disabled={busy}>{t("common.cancel")}</Button>
        <Button tone="primary" busy={busy} disabled={!canSave} testId="role-form-submit" onClick={() => void save()}>
          {editing ? t("roles.form_save_action") : t("roles.form_create_action")}
        </Button>
      </>}
    >
      <form className="space-y-4" data-role-form onSubmit={(e) => { e.preventDefault(); void save(); }}>
        <Field label={t("roles.field_name")}>
          <input className={inputClass} data-role-field="name" value={name} placeholder={t("roles.field_name_placeholder")} autoFocus
            onChange={(e) => onName(e.target.value)} />
        </Field>
        {!editing && (
          <Field label={t("roles.field_slug")} note={slugOk && !slugTaken ? t("roles.field_slug_note") : t("roles.field_slug_invalid")} error={Boolean(slug) && (!slugOk || slugTaken)}>
            <input className={inputClass} data-role-field="slug" value={slug} spellCheck={false}
              onChange={(e) => { setSlugEdited(true); setSlug(e.target.value); }} />
          </Field>
        )}
        <div>
          <span className="mb-1 block text-label font-medium text-ink-2">{t("roles.field_archetype")}</span>
          <Segmented<RoleArchetype> label={t("roles.field_archetype")} value={archetype} onChange={setArchetype}
            options={ARCHETYPES.map((a) => ({ v: a, label: archetypeLabel(a) }))} wrap />
        </div>
        <div>
          <span className="mb-1 block text-label font-medium text-ink-2">{t("roles.field_residency")}</span>
          <Segmented<RoleResidency> label={t("roles.field_residency")} value={residency} onChange={setResidency}
            options={[{ v: "on_demand", label: t("roles.residency_on_demand") }, { v: "resident", label: t("roles.residency_resident") }]} />
          <span className="mt-1 block text-submeta leading-relaxed text-ink-3">{t("roles.field_residency_note")}</span>
        </div>
        <Field label={t("roles.field_reports_to")}>
          <select className={inputClass} data-role-field="reports_to" value={reportsTo} disabled={lockedTarget}
            onChange={(e) => setReportsTo(e.target.value)}>
            <option value="">{t("roles.reports_to_root")}</option>
            {reportsTo && !choices.some((r) => r.id === reportsTo) && <option value={reportsTo}>{reportsTo}</option>}
            {choices.map((r) => <option key={r.id} value={r.id}>{r.spec.name}</option>)}
          </select>
        </Field>
        <Field label={t("roles.field_charter")}>
          <textarea className={textareaClass} rows={4} data-role-field="charter" value={charter}
            placeholder={t("roles.field_charter_placeholder")} onChange={(e) => setCharter(e.target.value)} />
        </Field>
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2">
          <Field label={t("roles.field_pool")}>
            <select className={inputClass} data-role-field="pool_id" value={poolId} onChange={(e) => setPoolId(e.target.value)}>
              <option value="">{t("roles.field_pool_default")}</option>
              {poolId && !pools.some((p) => p.id === poolId) && <option value={poolId}>{poolId}</option>}
              {pools.map((p) => <option key={p.id} value={p.id}>{p.name || p.id}</option>)}
            </select>
          </Field>
          <Field label={t("roles.field_machine")}>
            <select className={inputClass} data-role-field="machine_id" value={machineId} onChange={(e) => setMachineId(e.target.value)}>
              <option value="">{t("roles.field_machine_default")}</option>
              {machineId && !machines.some((m) => m.id === machineId) && <option value={machineId}>{machineId}</option>}
              {machines.map((m) => <option key={m.id} value={m.id}>{m.name || m.id}</option>)}
            </select>
          </Field>
        </div>
        <Field label={t("roles.field_cwd")}>
          <input className={inputClass} data-role-field="cwd" value={cwd} placeholder={t("roles.field_cwd_placeholder")} spellCheck={false}
            onChange={(e) => setCwd(e.target.value)} />
        </Field>
        <div>
          <span className="mb-1 block text-label font-medium text-ink-2">{t("roles.field_workspace")}</span>
          <Segmented<RoleWorkspaceMode> label={t("roles.field_workspace")} value={workspace} onChange={setWorkspace} wrap
            options={WORKSPACES.map((w) => ({ v: w, label: workspaceLabel(w) }))} />
        </div>
        <fieldset className="space-y-2">
          <legend className="mb-1 text-label font-medium text-ink-2">{t("roles.field_capabilities")}</legend>
          {CAPABILITY_KEYS.map((key) => (
            <label key={key} className="flex items-center gap-2 text-meta text-ink">
              <input type="checkbox" data-role-cap={key} checked={caps[key]} onChange={(e) => setCaps({ ...caps, [key]: e.target.checked })} />
              {capabilityLabel(key)}
            </label>
          ))}
        </fieldset>
        {error && <p role="alert" className="text-tree-row text-red">{error}</p>}
      </form>
    </Dialog>
  );
}
