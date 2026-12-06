// Create / Edit Project dialog (docs/assistant/projects.md).
// Uses Dialog and Form tokens from ui/atoms and views/assistant/parts.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { tRich } from "../../i18n/rich";
import { errorText } from "../../lib/api";
import {
  createProject,
  isValidProjectId,
  listProjectRoutingOptions,
  RESERVED_PROJECT_IDS,
  slugifyProjectName,
  updateProject,
  type LeaderSettings,
  type ProjectRecord,
  type ProjectRoutingOptions,
  type ProjectStatus,
} from "../../lib/projects";
import type { Machine } from "../../lib/types";
import { Button, cx, Dialog, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Field, inputClass, Segmented, textareaClass } from "../../views/assistant/parts";
import { onRulesLinkClick, rulesHref } from "./ProjectsTabs";

export function ProjectFormDialog({
  open,
  onClose,
  existing,
  existingIds,
  routingOptions,
  onSaved,
}: {
  open: boolean;
  onClose: () => void;
  /** When set, edits an existing project; otherwise creates a new one. */
  existing?: ProjectRecord | null;
  existingIds?: ReadonlySet<string>;
  routingOptions?: ProjectRoutingOptions;
  onSaved: (project: ProjectRecord) => void;
}) {
  const editing = Boolean(existing);
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  const [slugEdited, setSlugEdited] = useState(false);
  const [showSlug, setShowSlug] = useState(false);
  const [description, setDescription] = useState("");
  const [scope, setScope] = useState("");
  const [status, setStatus] = useState<ProjectStatus>("active");
  const [defaultPool, setDefaultPool] = useState("");
  const [escalationTargets, setEscalationTargets] = useState<string[]>([]);
  const [escalationInput, setEscalationInput] = useState("");
  const [loadedOptions, setLoadedOptions] = useState<ProjectRoutingOptions | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const options = routingOptions ?? loadedOptions ?? { nodePools: [], assistants: [] };

  useEffect(() => {
    if (!open || routingOptions) return;
    let active = true;
    void listProjectRoutingOptions().then((opts) => {
      if (active) setLoadedOptions(opts);
    });
    return () => {
      active = false;
    };
  }, [open, routingOptions]);

  useEffect(() => {
    if (!open) return;
    if (existing) {
      setName(existing.name);
      setSlug(existing.id);
      setSlugEdited(true);
      setShowSlug(false);
      setDescription(existing.description ?? "");
      setScope(existing.scope ?? "");
      const nextStatus: ProjectStatus =
        existing.status === "paused" || existing.status === "archived" || existing.status === "merged"
          ? existing.status
          : "active";
      setStatus(nextStatus);
      setDefaultPool(existing.default_pool ?? "");
      setEscalationTargets([...(existing.escalation_targets ?? [])]);
      setEscalationInput("");
    } else {
      setName("");
      setSlug("");
      setSlugEdited(false);
      setShowSlug(false);
      setDescription("");
      setScope("");
      setStatus("active");
      setDefaultPool("");
      setEscalationTargets([]);
      setEscalationInput("");
    }
    setBusy(false);
    setError("");
  }, [open, existing]);

  const effectiveSlug = editing ? (existing?.id ?? "") : (slugEdited ? slug.trim().toLowerCase() : name.trim() ? slugifyProjectName(name, existingIds) : "");
  const slugReserved = !editing && RESERVED_PROJECT_IDS.has(effectiveSlug);
  const slugInvalid = !editing && effectiveSlug !== "" && !isValidProjectId(effectiveSlug);
  const canSubmit = !busy && name.trim().length > 0 && name.trim().length <= 80 && (editing || isValidProjectId(effectiveSlug));

  const commitEscalation = (raw: string) => {
    const parts = raw
      .split(/[,，\n]/)
      .map((s) => s.trim())
      .filter(Boolean);
    if (parts.length === 0) return;
    setEscalationTargets((prev) => {
      const next = [...prev];
      for (const p of parts) if (!next.includes(p)) next.push(p);
      return next;
    });
    setEscalationInput("");
  };

  const toggleEscalation = (id: string) => {
    setEscalationTargets((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  };

  const save = async () => {
    if (!canSubmit) return;
    setBusy(true);
    setError("");
    const pendingEsc = escalationInput
      .split(/[,，\n]/)
      .map((s) => s.trim())
      .filter(Boolean);
    const mergedEsc = [...escalationTargets];
    for (const p of pendingEsc) if (!mergedEsc.includes(p)) mergedEsc.push(p);
    const trimmedPool = defaultPool.trim();

    try {
      const saved = existing
        ? await updateProject(existing.id, {
            ...existing,
            name: name.trim(),
            description: description.trim(),
            scope: scope.trim(),
            status,
            merged_into: status === "merged" ? existing.merged_into : "",
            ...(trimmedPool || existing.default_pool !== undefined ? { default_pool: trimmedPool } : {}),
            ...(mergedEsc.length > 0 || existing.escalation_targets !== undefined
              ? { escalation_targets: mergedEsc }
              : {}),
          })
        : await createProject({
            id: effectiveSlug,
            name: name.trim(),
            description: description.trim(),
            scope: scope.trim(),
            status: "active",
            ...(trimmedPool ? { default_pool: trimmedPool } : {}),
            ...(mergedEsc.length > 0 ? { escalation_targets: mergedEsc } : {}),
            signals: {},
          });
      toast(t(editing ? "projects.saved_toast" : "projects.created_toast", { name: saved.name }), "ok");
      onSaved(saved);
      onClose();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    void save();
  };

  return (
    <Dialog
      open={open}
      onClose={() => !busy && onClose()}
      title={t(editing ? "projects.edit_title" : "projects.new_title")}
      width={500}
      footer={
        <>
          <Button tone="quiet" onClick={onClose} disabled={busy}>
            {t("common.cancel")}
          </Button>
          <Button tone="primary" busy={busy} disabled={!canSubmit} onClick={() => void save()}>
            {t(editing ? "projects.save_action" : "projects.create_action")}
          </Button>
        </>
      }
    >
      <form onSubmit={submit} className="space-y-4">
        <Field label={t("projects.field_name")}>
          <input
            autoFocus
            required
            maxLength={80}
            value={name}
            onChange={(e) => setName(e.target.value)}
            placeholder={t("projects.field_name_placeholder")}
            className={inputClass}
          />
        </Field>

        {!editing && (
          showSlug || slugInvalid || slugReserved ? (
            <Field
              label={t("projects.field_id")}
              error={slugInvalid || slugReserved}
              note={
                slugReserved
                  ? t("projects.field_id_reserved")
                  : slugInvalid
                    ? t("projects.field_id_invalid")
                    : t("projects.field_id_hint")
              }
            >
              <input
                value={slugEdited ? slug : effectiveSlug}
                onChange={(e) => {
                  setSlugEdited(true);
                  setSlug(e.target.value);
                }}
                maxLength={128}
                spellCheck={false}
                autoCapitalize="none"
                placeholder={t("projects.field_id_placeholder")}
                className={`${inputClass} font-mono text-[12.5px]`}
              />
            </Field>
          ) : (
            <div className="flex items-center justify-between gap-2 text-[12px] text-ink-3">
              <span className="truncate font-mono">
                {effectiveSlug ? `/project/${effectiveSlug}` : t("projects.field_id_auto")}
              </span>
              <button
                type="button"
                onClick={() => setShowSlug(true)}
                className="touch-hit shrink-0 whitespace-nowrap font-sans font-medium text-ink-2 underline-offset-2 hover:text-ink hover:underline"
              >
                {t("projects.field_id_customize")}
              </button>
            </div>
          )
        )}

        <Field label={t("projects.field_description")}>
          <input
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            placeholder={t("projects.field_description_placeholder")}
            className={inputClass}
          />
        </Field>

        <Field
          label={t("projects.field_scope")}
          note={tRich("projects.field_scope_hint", {
            rules: (
              <a
                href={rulesHref()}
                data-scope-rules-link
                onClick={(e) => {
                  e.stopPropagation();
                  onClose();
                  onRulesLinkClick(e);
                }}
                className="font-medium text-accent-ink underline-offset-2 hover:underline"
              >
                {t("projects.tab_rules")}
              </a>
            ),
          })}
        >
          <textarea
            rows={3}
            value={scope}
            onChange={(e) => setScope(e.target.value)}
            placeholder={t("projects.field_scope_placeholder")}
            className={textareaClass}
          />
        </Field>

        {editing && existing?.status !== "merged" && (
          <Field label={t("projects.field_status")}>
            <Segmented<ProjectStatus>
              label={t("projects.field_status")}
              value={status}
              onChange={setStatus}
              options={[
                { v: "active", label: t("projects.status_active") },
                { v: "paused", label: t("projects.status_paused") },
                { v: "archived", label: t("projects.status_archived") },
              ]}
            />
          </Field>
        )}

        <Field label={t("projects.field_default_pool")} note={t("projects.field_default_pool_hint")}>
          {options.nodePools.length > 0 ? (
            <select
              value={defaultPool}
              onChange={(e) => setDefaultPool(e.target.value)}
              data-project-field="default_pool"
              className={inputClass}
            >
              <option value="">{t("projects.field_default_pool_inherit")}</option>
              {defaultPool && !options.nodePools.some((p) => p.id === defaultPool) && (
                <option value={defaultPool}>{defaultPool}</option>
              )}
              {options.nodePools.map((p) => (
                <option key={p.id} value={p.id}>
                  {p.name} ({p.id})
                </option>
              ))}
            </select>
          ) : (
            <input
              value={defaultPool}
              onChange={(e) => setDefaultPool(e.target.value)}
              placeholder={t("projects.field_default_pool_placeholder")}
              data-project-field="default_pool"
              spellCheck={false}
              className={`${inputClass} font-mono text-[12.5px]`}
            />
          )}
        </Field>

        <div className="space-y-1.5">
          <span className="block text-[12px] font-medium text-ink-2">{t("projects.field_escalation_targets")}</span>
          <p className="text-[11.5px] leading-relaxed text-ink-3">{t("projects.field_escalation_hint")}</p>
          {options.assistants.length > 0 ? (
            <div className="flex flex-wrap gap-1.5" role="group" aria-label={t("projects.field_escalation_targets")}>
              {options.assistants.map((a) => {
                const selected = escalationTargets.includes(a.id);
                return (
                  <button
                    key={a.id}
                    type="button"
                    aria-pressed={selected}
                    data-project-escalation={a.id}
                    onClick={() => toggleEscalation(a.id)}
                    className={cx(
                      "touch-hit inline-flex h-8 items-center gap-1.5 whitespace-nowrap rounded-full px-3 text-[12px] font-medium transition-colors",
                      selected
                        ? "bg-accent-tint text-accent-ink shadow-hairline"
                        : "bg-field text-ink-2 hover:bg-hover hover:text-ink",
                    )}
                  >
                    {selected && <Icon name="check" size={12} />}
                    <span>{a.name}</span>
                  </button>
                );
              })}
            </div>
          ) : (
            <>
              {escalationTargets.length > 0 && (
                <div className="flex flex-wrap gap-1.5">
                  {escalationTargets.map((target) => (
                    <span
                      key={target}
                      className="inline-flex h-7 items-center gap-1 rounded-full bg-field pl-2.5 pr-1 font-mono text-[12px] text-ink shadow-hairline"
                    >
                      <span>{target}</span>
                      <button
                        type="button"
                        aria-label={t("projects.field_escalation_remove", { target })}
                        onClick={() => setEscalationTargets((prev) => prev.filter((x) => x !== target))}
                        className="touch-hit flex size-5 items-center justify-center rounded-full text-ink-3 hover:bg-hover hover:text-ink"
                      >
                        <Icon name="x" size={11} />
                      </button>
                    </span>
                  ))}
                </div>
              )}
              <div className="flex items-center gap-2">
                <input
                  value={escalationInput}
                  onChange={(e) => setEscalationInput(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter" || e.key === ",") {
                      e.preventDefault();
                      commitEscalation(escalationInput);
                    }
                  }}
                  placeholder={t("projects.field_escalation_placeholder")}
                  data-project-field="escalation_targets"
                  spellCheck={false}
                  className={`${inputClass} font-mono text-[12.5px]`}
                />
                <Button
                  size="sm"
                  tone="secondary"
                  disabled={!escalationInput.trim()}
                  onClick={() => commitEscalation(escalationInput)}
                >
                  {t("projects.rule_cond_keyword_add")}
                </Button>
              </div>
            </>
          )}
        </div>

        {error && (
          <p role="alert" className="rounded-control bg-red-tint px-3 py-2 text-[12.5px] text-red">
            {error}
          </p>
        )}
      </form>
    </Dialog>
  );
}

export function LeaderSettingsDialog({
  settings,
  machines,
  onClose,
  onSave,
}: {
  settings: LeaderSettings;
  machines: Machine[];
  onClose: () => void;
  onSave: (settings: LeaderSettings) => Promise<void>;
}) {
  // Only the pool, the computer pin and the directory are edited; launch fields saved before pools are shown, never sent.
  const [draft, setDraft] = useState<LeaderSettings>({ pool_id: settings.pool_id, machine_id: settings.machine_id, cwd: settings.cwd });
  const [pools, setPools] = useState<ProjectRoutingOptions["nodePools"]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const legacy = [settings.launcher, settings.model, settings.effort].filter(Boolean).join(" · ");

  useEffect(() => {
    let active = true;
    void listProjectRoutingOptions().then((options) => {
      if (active) setPools(options.nodePools);
    });
    return () => { active = false; };
  }, []);

  const save = async () => {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await onSave({
        ...(draft.pool_id ? { pool_id: draft.pool_id } : {}),
        ...(draft.machine_id ? { machine_id: draft.machine_id } : {}),
        ...(draft.cwd?.trim() ? { cwd: draft.cwd.trim() } : {}),
      });
      onClose();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={() => !busy && onClose()}
      title={t("projects.manager_edit")}
      width={500}
      footer={<>
        <Button tone="quiet" onClick={onClose} disabled={busy}>{t("common.cancel")}</Button>
        <Button tone="primary" busy={busy} onClick={() => void save()}>{t("projects.save_action")}</Button>
      </>}
    >
      <form className="space-y-4" onSubmit={(event) => { event.preventDefault(); void save(); }}>
        <Field label={t("projects.manager_pool")} note={t("projects.manager_pool_hint")}>
          <select
            value={draft.pool_id ?? ""}
            className={inputClass}
            data-leader-field="pool_id"
            onChange={(event) => setDraft({ ...draft, pool_id: event.target.value })}
          >
            <option value="">{t("projects.manager_default_pool")}</option>
            {draft.pool_id && !pools.some((pool) => pool.id === draft.pool_id) && (
              <option value={draft.pool_id}>{draft.pool_id}</option>
            )}
            {pools.map((pool) => <option key={pool.id} value={pool.id}>{pool.name || pool.id}</option>)}
          </select>
        </Field>
        {legacy && (
          <p className="rounded-control bg-field px-3 py-2 text-[12px] text-ink-3" data-leader-legacy>
            {t("projects.manager_legacy_note", { launch: legacy })}
          </p>
        )}
        <Field label={t("projects.manager_machine")} note={t("projects.manager_machine_hint")}>
          <select
            className={inputClass}
            data-leader-field="machine_id"
            value={draft.machine_id ?? ""}
            onChange={(event) => setDraft({ ...draft, machine_id: event.target.value })}
          >
            <option value="">{t("projects.manager_default_machine")}</option>
            {draft.machine_id && !machines.some((machine) => machine.id === draft.machine_id) && (
              <option value={draft.machine_id}>{draft.machine_id}</option>
            )}
            {machines.map((machine) => <option key={machine.id} value={machine.id}>{machine.name || machine.id}</option>)}
          </select>
        </Field>
        <Field label={t("projects.manager_cwd")} note={t("projects.manager_cwd_hint")}>
          <input
            className={inputClass}
            data-leader-field="cwd"
            value={draft.cwd ?? ""}
            onChange={(event) => setDraft({ ...draft, cwd: event.target.value })}
            spellCheck={false}
          />
        </Field>
        {error && <p role="alert" className="rounded-control bg-red-tint px-3 py-2 text-red">{error}</p>}
      </form>
    </Dialog>
  );
}
