// Create / Edit Project Rule dialog (docs/assistant/projects.md "Automatic sorting").
// Builds payloads for POST /api/v1/project-rules and PUT /api/v1/project-rules/{id},
// preserving scoped channel_refs and displaying server validation messages inline.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import {
  createProjectRule,
  ruleValidationMessage,
  updateProjectRule,
  type ExternalRef,
  type ProjectFolder,
  type ProjectRecord,
  type ProjectRule,
  type ProjectRuleInput,
  type ProjectRuleset,
  type ProjectSubjectKind,
} from "../../lib/projects";
import { useStore } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { Button, cx, Dialog, IconButton, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Field, inputClass, Switch, textareaClass } from "../../views/assistant/parts";
import { statusLabel } from "./ProjectsListView";
import { resolveMachineLabel, subjectKindLabel } from "./ProjectsTabs";

const ALL_KINDS: readonly ProjectSubjectKind[] = ["session", "todo", "inbox_item"];

interface FolderDraft {
  machine_id: string;
  pattern: string;
}

function dedupeStrings(values: readonly string[]): string[] {
  const out: string[] = [];
  for (const raw of values) {
    const trimmed = raw.trim();
    if (trimmed && !out.includes(trimmed)) out.push(trimmed);
  }
  return out;
}

export function RuleFormDialog({
  open,
  onClose,
  existing,
  projects,
  defaultProjectId,
  machinesOverride,
  onSaved,
}: {
  open: boolean;
  onClose: () => void;
  /** When set, edits an existing rule; otherwise creates a new one. */
  existing?: ProjectRule | null;
  projects: readonly ProjectRecord[];
  /** Optional target project prefilled when adding a rule from a project page. */
  defaultProjectId?: string;
  /** Optional machine list override for deterministic tests or showcases. */
  machinesOverride?: readonly Machine[];
  onSaved: (ruleset: ProjectRuleset) => void;
}) {
  const editing = Boolean(existing);
  const storeMachines = useStore((s) => s.machines);
  const machines = machinesOverride ?? storeMachines;

  const [projectId, setProjectId] = useState("");
  const [enabled, setEnabled] = useState(true);
  const [kinds, setKinds] = useState<ProjectSubjectKind[]>(["session", "todo", "inbox_item"]);
  const [folders, setFolders] = useState<FolderDraft[]>([]);
  const [repos, setRepos] = useState<string[]>([]);
  const [keywords, setKeywords] = useState<string[]>([]);
  const [keywordInput, setKeywordInput] = useState("");
  const [channels, setChannels] = useState<string[]>([]);
  const [channelRefs, setChannelRefs] = useState<ExternalRef[]>([]);
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  const orderedProjects = useMemo(() => {
    const active = projects.filter((p) => p.status === "active");
    const other = projects.filter((p) => p.status !== "active");
    return [...active, ...other];
  }, [projects]);

  useEffect(() => {
    if (!open) return;
    if (existing) {
      setProjectId(existing.project_id);
      setEnabled(existing.enabled);
      setKinds(existing.subject_kinds.length > 0 ? [...existing.subject_kinds] : ["session"]);
      setFolders((existing.conditions.folders ?? []).map((f) => ({ machine_id: f.machine_id || "*", pattern: f.pattern })));
      setRepos([...(existing.conditions.repos ?? [])]);
      setKeywords([...(existing.conditions.keywords ?? [])]);
      setKeywordInput("");
      setChannels([...(existing.conditions.channels ?? [])]);
      setChannelRefs([...(existing.conditions.channel_refs ?? [])]);
      setNote(existing.note ?? "");
    } else {
      const initialProject =
        defaultProjectId ||
        projects.find((p) => p.status === "active")?.id ||
        projects[0]?.id ||
        "";
      setProjectId(initialProject);
      setEnabled(true);
      setKinds(["session", "todo", "inbox_item"]);
      setFolders([]);
      setRepos([]);
      setKeywords([]);
      setKeywordInput("");
      setChannels([]);
      setChannelRefs([]);
      setNote("");
    }
    setBusy(false);
    setError("");
  }, [open, existing, defaultProjectId, projects]);

  const toggleKind = (kind: ProjectSubjectKind) => {
    setKinds((prev) => (prev.includes(kind) ? prev.filter((k) => k !== kind) : [...prev, kind]));
  };

  const commitKeywords = (raw: string) => {
    const parts = raw
      .split(/[,，\n]/)
      .map((s) => s.trim())
      .filter(Boolean);
    if (parts.length === 0) return;
    setKeywords((prev) => dedupeStrings([...prev, ...parts]));
    setKeywordInput("");
  };

  const buildPayload = (): ProjectRuleInput => {
    const pendingKeywords = keywordInput
      .split(/[,，\n]/)
      .map((s) => s.trim())
      .filter(Boolean);
    const allKeywords = dedupeStrings([...keywords, ...pendingKeywords]);
    const cleanFolders: ProjectFolder[] = folders
      .map((f) => ({ machine_id: f.machine_id.trim() || "*", pattern: f.pattern.trim() }))
      .filter((f) => f.pattern !== "");
    const cleanRepos = dedupeStrings(repos);
    const cleanChannels = dedupeStrings(channels);

    const conditions: ProjectRuleInput["conditions"] = {};
    if (cleanFolders.length > 0) conditions.folders = cleanFolders;
    if (cleanRepos.length > 0) conditions.repos = cleanRepos;
    if (allKeywords.length > 0) conditions.keywords = allKeywords;
    if (cleanChannels.length > 0) conditions.channels = cleanChannels;
    if (channelRefs.length > 0) conditions.channel_refs = channelRefs;

    const trimmedNote = note.trim();
    return {
      enabled,
      subject_kinds: kinds,
      conditions,
      project_id: projectId,
      ...(trimmedNote ? { note: trimmedNote } : {}),
    };
  };

  const save = async () => {
    if (busy) return;
    const payload = buildPayload();
    if (!payload.project_id) {
      setError(t("projects.rule_err_target_missing"));
      return;
    }
    setBusy(true);
    setError("");
    try {
      const saved = existing
        ? await updateProjectRule(existing.id, payload)
        : await createProjectRule(payload);
      toast(t(editing ? "projects.rules_saved_toast" : "projects.rules_created_toast"), "ok");
      onSaved(saved);
      onClose();
    } catch (err) {
      setError(ruleValidationMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    void save();
  };

  const hasCurrentProject = !projectId || orderedProjects.some((p) => p.id === projectId);

  return (
    <Dialog
      open={open}
      onClose={() => !busy && onClose()}
      title={t(editing ? "projects.rule_form_edit_title" : "projects.rule_form_new_title")}
      width={560}
      footer={
        <>
          <Button tone="quiet" onClick={onClose} disabled={busy}>
            {t("common.cancel")}
          </Button>
          <Button tone="primary" busy={busy} onClick={() => void save()} testId="rule-form-save">
            {t(editing ? "projects.rule_form_save_action" : "projects.rule_form_create_action")}
          </Button>
        </>
      }
    >
      <form onSubmit={submit} className="space-y-4">
        <div className="flex flex-wrap items-end gap-3">
          <div className="min-w-0 flex-1">
            <Field label={t("projects.rule_field_target")}>
              <select
                value={projectId}
                onChange={(e) => setProjectId(e.target.value)}
                data-rule-field="project_id"
                className={inputClass}
              >
                <option value="">{t("projects.rule_field_target_placeholder")}</option>
                {!hasCurrentProject && <option value={projectId}>{projectId}</option>}
                {orderedProjects.map((p) => (
                  <option key={p.id} value={p.id}>
                    {p.status === "active" ? p.name : `${p.name} (${statusLabel(p.status)})`}
                  </option>
                ))}
              </select>
            </Field>
          </div>
          <div className="flex h-9 shrink-0 items-center gap-2 rounded-control bg-inset px-3 shadow-hairline">
            <span className="text-[12.5px] font-medium text-ink-2">{t("projects.rule_field_enabled")}</span>
            <Switch checked={enabled} onChange={setEnabled} label={t("projects.rule_field_enabled")} />
          </div>
        </div>

        <div>
          <span className="mb-1.5 block text-[12px] font-medium text-ink-2">{t("projects.rule_field_kinds")}</span>
          <div className="flex flex-wrap gap-2" role="group" aria-label={t("projects.rule_field_kinds")}>
            {ALL_KINDS.map((kind) => {
              const selected = kinds.includes(kind);
              return (
                <button
                  key={kind}
                  type="button"
                  aria-pressed={selected}
                  data-rule-kind={kind}
                  onClick={() => toggleKind(kind)}
                  className={cx(
                    "touch-hit inline-flex h-8 items-center gap-1.5 whitespace-nowrap rounded-control px-3 text-[12.5px] font-medium transition-colors",
                    selected
                      ? "bg-accent-tint text-accent-ink shadow-hairline"
                      : "bg-field text-ink-2 hover:bg-hover hover:text-ink",
                  )}
                >
                  {selected && <Icon name="check" size={13} />}
                  <span>{subjectKindLabel(kind)}</span>
                </button>
              );
            })}
          </div>
        </div>

        <div className="space-y-3 rounded-control bg-inset p-3.5 shadow-hairline">
          <div>
            <div className="text-[12px] font-medium text-ink-2">{t("projects.rule_field_conditions")}</div>
            <p className="mt-0.5 text-[12px] leading-relaxed text-ink-2">{t("projects.rule_field_conditions_hint")}</p>
          </div>

          {/* Folders: machine picker + path pattern */}
          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[12px] font-medium text-ink-2">{t("projects.rule_cond_folders")}</span>
              <Button
                size="sm"
                tone="quiet"
                icon="plus"
                testId="rule-add-folder"
                onClick={() => setFolders((prev) => [...prev, { machine_id: "*", pattern: "" }])}
              >
                {t("projects.rule_cond_add_folder")}
              </Button>
            </div>
            {folders.map((folder, idx) => {
              const knownMachine =
                folder.machine_id === "*" || machines.some((m) => m.id === folder.machine_id);
              return (
                <div key={idx} className="flex flex-col gap-2 sm:flex-row sm:items-center" data-rule-folder-row={idx}>
                  <select
                    value={folder.machine_id}
                    aria-label={t("projects.rule_cond_machine_aria")}
                    onChange={(e) =>
                      setFolders((prev) =>
                        prev.map((row, i) => (i === idx ? { ...row, machine_id: e.target.value } : row)),
                      )
                    }
                    className={cx(inputClass, "shrink-0 sm:w-48")}
                  >
                    <option value="*">{t("projects.rule_cond_machine_any")}</option>
                    {!knownMachine && folder.machine_id && (
                      <option value={folder.machine_id}>{folder.machine_id}</option>
                    )}
                    {machines.map((m) => (
                      <option key={m.id} value={m.id}>
                        {resolveMachineLabel(m.id, machines)}
                      </option>
                    ))}
                  </select>
                  <input
                    value={folder.pattern}
                    onChange={(e) =>
                      setFolders((prev) =>
                        prev.map((row, i) => (i === idx ? { ...row, pattern: e.target.value } : row)),
                      )
                    }
                    placeholder={t("projects.rule_cond_folder_placeholder")}
                    spellCheck={false}
                    className={cx(inputClass, "font-mono text-[12.5px]")}
                  />
                  <IconButton
                    icon="x"
                    label={t("projects.rule_cond_remove_row")}
                    onClick={() => setFolders((prev) => prev.filter((_, i) => i !== idx))}
                  />
                </div>
              );
            })}
          </div>

          {/* Repositories */}
          <AndDivider />
          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[12px] font-medium text-ink-2">{t("projects.rule_cond_repos")}</span>
              <Button
                size="sm"
                tone="quiet"
                icon="plus"
                testId="rule-add-repo"
                onClick={() => setRepos((prev) => [...prev, ""])}
              >
                {t("projects.rule_cond_add_repo")}
              </Button>
            </div>
            {repos.map((repo, idx) => (
              <div key={idx} className="flex items-center gap-2" data-rule-repo-row={idx}>
                <input
                  value={repo}
                  onChange={(e) =>
                    setRepos((prev) => prev.map((v, i) => (i === idx ? e.target.value : v)))
                  }
                  placeholder={t("projects.rule_cond_repo_placeholder")}
                  spellCheck={false}
                  className={cx(inputClass, "font-mono text-[12.5px]")}
                />
                <IconButton
                  icon="x"
                  label={t("projects.rule_cond_remove_row")}
                  onClick={() => setRepos((prev) => prev.filter((_, i) => i !== idx))}
                />
              </div>
            ))}
          </div>

          {/* Keywords as chips */}
          <AndDivider />
          <div className="space-y-1.5">
            <span className="block text-[12px] font-medium text-ink-2">{t("projects.rule_cond_keywords")}</span>
            {keywords.length > 0 && (
              <div className="flex flex-wrap gap-1.5" data-rule-keyword-chips>
                {keywords.map((kw) => (
                  <span
                    key={kw}
                    className="inline-flex h-7 items-center gap-1 rounded-full bg-surface pl-2.5 pr-1 text-[12px] text-ink shadow-hairline"
                  >
                    <span>{kw}</span>
                    <button
                      type="button"
                      aria-label={t("projects.rule_cond_keyword_remove", { keyword: kw })}
                      onClick={() => setKeywords((prev) => prev.filter((item) => item !== kw))}
                      className="touch-hit flex size-5 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover hover:text-ink"
                    >
                      <Icon name="x" size={11} />
                    </button>
                  </span>
                ))}
              </div>
            )}
            <div className="flex items-center gap-2">
              <input
                value={keywordInput}
                onChange={(e) => setKeywordInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" || e.key === ",") {
                    e.preventDefault();
                    commitKeywords(keywordInput);
                  }
                }}
                placeholder={t("projects.rule_cond_keyword_placeholder")}
                data-rule-keyword-input
                className={inputClass}
              />
              <Button
                size="sm"
                tone="secondary"
                disabled={!keywordInput.trim()}
                onClick={() => commitKeywords(keywordInput)}
                testId="rule-add-keyword"
              >
                {t("projects.rule_cond_keyword_add")}
              </Button>
            </div>
          </div>

          {/* Source channels */}
          <AndDivider />
          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[12px] font-medium text-ink-2">{t("projects.rule_cond_channels")}</span>
              <Button
                size="sm"
                tone="quiet"
                icon="plus"
                testId="rule-add-channel"
                onClick={() => setChannels((prev) => [...prev, ""])}
              >
                {t("projects.rule_cond_add_channel")}
              </Button>
            </div>
            {channels.map((ch, idx) => (
              <div key={idx} className="flex items-center gap-2" data-rule-channel-row={idx}>
                <input
                  value={ch}
                  onChange={(e) =>
                    setChannels((prev) => prev.map((v, i) => (i === idx ? e.target.value : v)))
                  }
                  placeholder={t("projects.rule_cond_channel_placeholder")}
                  spellCheck={false}
                  className={cx(inputClass, "font-mono text-[12.5px]")}
                />
                <IconButton
                  icon="x"
                  label={t("projects.rule_cond_remove_row")}
                  onClick={() => setChannels((prev) => prev.filter((_, i) => i !== idx))}
                />
              </div>
            ))}
          </div>
        </div>

        <Field label={t("projects.rule_field_note")}>
          <textarea
            rows={2}
            value={note}
            onChange={(e) => setNote(e.target.value)}
            placeholder={t("projects.rule_field_note_placeholder")}
            data-rule-field="note"
            className={textareaClass}
          />
        </Field>

        {error && (
          <p role="alert" data-rule-form-error className="rounded-control bg-red-tint px-3 py-2 text-[12.5px] text-red">
            {error}
          </p>
        )}
      </form>
    </Dialog>
  );
}

/** Separates condition types; the server requires every filled type to match. */
function AndDivider() {
  return (
    <div className="flex items-center gap-2" aria-hidden="true" data-rule-and-divider>
      <span className="h-px flex-1 bg-line" />
      <span className="text-[11px] font-semibold uppercase tracking-wide text-ink-3">{t("projects.rule_cond_and")}</span>
      <span className="h-px flex-1 bg-line" />
    </div>
  );
}
