// Create / Edit Project dialog (docs/assistant/projects.md).
// Uses Dialog and Form tokens from ui/atoms and views/assistant/parts.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import {
  createProject,
  isValidProjectId,
  RESERVED_PROJECT_IDS,
  slugifyProjectName,
  updateProject,
  type ProjectRecord,
  type ProjectStatus,
} from "../../lib/projects";
import { Button, Dialog, toast } from "../../ui/atoms";
import { Field, inputClass, Segmented, textareaClass } from "../assistant/parts";

export function ProjectFormDialog({
  open,
  onClose,
  existing,
  existingIds,
  onSaved,
}: {
  open: boolean;
  onClose: () => void;
  /** When set, edits an existing project; otherwise creates a new one. */
  existing?: ProjectRecord | null;
  existingIds?: ReadonlySet<string>;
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
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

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
    } else {
      setName("");
      setSlug("");
      setSlugEdited(false);
      setShowSlug(false);
      setDescription("");
      setScope("");
      setStatus("active");
    }
    setBusy(false);
    setError("");
  }, [open, existing]);

  const effectiveSlug = editing ? (existing?.id ?? "") : (slugEdited ? slug.trim().toLowerCase() : name.trim() ? slugifyProjectName(name, existingIds) : "");
  const slugReserved = !editing && RESERVED_PROJECT_IDS.has(effectiveSlug);
  const slugInvalid = !editing && effectiveSlug !== "" && !isValidProjectId(effectiveSlug);
  const canSubmit = !busy && name.trim().length > 0 && name.trim().length <= 80 && (editing || isValidProjectId(effectiveSlug));

  const save = async () => {
    if (!canSubmit) return;
    setBusy(true);
    setError("");
    try {
      const saved = existing
        ? await updateProject(existing.id, {
            ...existing,
            name: name.trim(),
            description: description.trim(),
            scope: scope.trim(),
            status,
            merged_into: status === "merged" ? existing.merged_into : "",
          })
        : await createProject({
            id: effectiveSlug,
            name: name.trim(),
            description: description.trim(),
            scope: scope.trim(),
            status: "active",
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

        <Field label={t("projects.field_scope")} note={t("projects.field_scope_hint")}>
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

        {error && (
          <p role="alert" className="rounded-control bg-red-tint px-3 py-2 text-[12.5px] text-red">
            {error}
          </p>
        )}
      </form>
    </Dialog>
  );
}
