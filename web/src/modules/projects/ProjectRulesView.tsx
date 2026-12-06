// Global ordered Project Rules page (/projects/rules).
// Shows the single if / else-if ruleset from top to bottom with drag + up/down reordering
// (atomic revision check via PUT /api/v1/project-rules/order), conflict warnings,
// create/edit dialog, delete confirmation, and interactive Test panel.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import {
  deleteProjectRule,
  formatRuleSummary,
  isStaleRevisionError,
  listProjectRuleConflicts,
  listProjectRules,
  listProjects,
  moveRuleInList,
  reorderProjectRules,
  updateProjectRule,
  type ProjectRecord,
  type ProjectRule,
  type ProjectRuleset,
  type ProjectRuleTestResult,
  type ProjectRuleWarning,
} from "../../lib/projects";
import { href, onLinkClick } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { Button, cx, Dialog, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ListError } from "../../ui/ListError";
import { Empty, Switch, Tag } from "../../views/assistant/parts";
import { Pill } from "../../views/settings/SettingsParts";
import {
  formatRuleWarning,
  projectRoute,
  ProjectsTopTabs,
  resolveMachineLabel,
  subjectKindLabel,
  type RulesRouteState,
} from "./ProjectsTabs";
import { RuleFormDialog } from "./RuleFormDialog";
import { RuleTestPanel } from "./RuleTestPanel";

export interface ProjectRulesSnapshot {
  ruleset: ProjectRuleset;
  projects: ProjectRecord[];
  warnings?: ProjectRuleWarning[];
  machines?: Machine[];
  testOpen?: boolean;
  testMode?: "item" | "attributes";
  testResult?: ProjectRuleTestResult | null;
  staleRevision?: boolean;
  editingRule?: ProjectRule | null;
  creatingRule?: boolean;
}

export function ProjectRulesView({
  onToggleSidebar,
  initialData,
}: {
  onToggleSidebar: () => void;
  /** Optional static snapshot for tests or visual showcases; skips network fetches when provided. */
  initialData?: ProjectRulesSnapshot;
}) {
  const [ruleset, setRuleset] = useState<ProjectRuleset | null>(() => initialData?.ruleset ?? null);
  const [projects, setProjects] = useState<ProjectRecord[]>(() => initialData?.projects ?? []);
  const [warnings, setWarnings] = useState<ProjectRuleWarning[]>(() => initialData?.warnings ?? []);
  const [error, setError] = useState("");
  const [staleRevision, setStaleRevision] = useState(() => Boolean(initialData?.staleRevision));
  const [reordering, setReordering] = useState(false);
  const [togglingId, setTogglingId] = useState<string | null>(null);
  const [draggingId, setDraggingId] = useState<string | null>(null);
  const [dragOverId, setDragOverId] = useState<string | null>(null);
  const [formOpen, setFormOpen] = useState(() => Boolean(initialData?.creatingRule || initialData?.editingRule));
  const [editingRule, setEditingRule] = useState<ProjectRule | null>(() => initialData?.editingRule ?? null);
  const [defaultProjectId, setDefaultProjectId] = useState<string | undefined>(undefined);
  const [deletingRule, setDeletingRule] = useState<{ rule: ProjectRule; number: number } | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [testOpen, setTestOpen] = useState(() => Boolean(initialData?.testOpen || initialData?.testResult));
  const seq = useRef(0);
  const consumedState = useRef(false);

  const storeMachines = useStore((s) => s.machines);
  const machines = initialData?.machines ?? storeMachines;

  const refreshConflicts = useCallback(async () => {
    if (initialData) return;
    try {
      const next = await listProjectRuleConflicts();
      setWarnings(next);
    } catch {
      // Conflict hints are advisory and never block managing rules.
    }
  }, [initialData]);

  const load = useCallback(async () => {
    if (initialData) return;
    const mine = ++seq.current;
    setError("");
    try {
      const [set, proj, conflictList] = await Promise.all([
        listProjectRules(),
        listProjects().catch(() => [] as ProjectRecord[]),
        listProjectRuleConflicts().catch(() => [] as ProjectRuleWarning[]),
      ]);
      if (mine !== seq.current) return;
      setRuleset(set);
      setProjects(proj);
      setWarnings(conflictList);
      setStaleRevision(false);
    } catch (err) {
      if (mine !== seq.current) return;
      setError(errorText(err));
    }
  }, [initialData]);

  useEffect(() => {
    void load();
  }, [load]);

  // Honor one-shot navigation state from a Project detail page (Edit a specific rule or Add rule for a project).
  useEffect(() => {
    if (consumedState.current || !ruleset || initialData) return;
    const state = (history.state as RulesRouteState | null) ?? null;
    if (!state?.editRuleId && !state?.addForProjectId) return;
    consumedState.current = true;
    if (state.editRuleId) {
      const found = ruleset.rules.find((r) => r.id === state.editRuleId);
      if (found) {
        setEditingRule(found);
        setDefaultProjectId(undefined);
        setFormOpen(true);
      }
    } else if (state.addForProjectId) {
      setEditingRule(null);
      setDefaultProjectId(state.addForProjectId);
      setFormOpen(true);
    }
    try {
      const { editRuleId: _e, addForProjectId: _a, ...rest } = state;
      history.replaceState(Object.keys(rest).length ? rest : null, "", location.href);
    } catch {
      // ignore restricted history environments
    }
  }, [ruleset, initialData]);

  const rules = useMemo(() => ruleset?.rules ?? [], [ruleset]);
  const projectById = useMemo(() => new Map(projects.map((p) => [p.id, p])), [projects]);
  const warningsByRule = useMemo(() => {
    const map = new Map<string, ProjectRuleWarning[]>();
    for (const w of warnings) {
      const list = map.get(w.rule_id);
      if (list) list.push(w);
      else map.set(w.rule_id, [w]);
    }
    return map;
  }, [warnings]);

  const machineName = useCallback(
    (id: string) => resolveMachineLabel(id, machines),
    [machines],
  );

  const commitReorder = async (fromIndex: number, toIndex: number) => {
    if (!ruleset || reordering || staleRevision || fromIndex === toIndex) return;
    const previous = ruleset;
    const nextRules = moveRuleInList(ruleset.rules, fromIndex, toIndex);
    setRuleset({ ...ruleset, rules: nextRules });
    setReordering(true);
    setStaleRevision(false);
    try {
      const saved = await reorderProjectRules({
        revision: previous.revision,
        ids: nextRules.map((r) => r.id),
      });
      setRuleset(saved);
      toast(t("projects.rules_reordered_toast"), "ok");
      void refreshConflicts();
    } catch (err) {
      setRuleset(previous);
      if (isStaleRevisionError(err)) {
        setStaleRevision(true);
      } else {
        toast(errorText(err), "error");
      }
    } finally {
      setReordering(false);
    }
  };

  const handleToggleEnabled = async (rule: ProjectRule, nextEnabled: boolean) => {
    if (togglingId || staleRevision) return;
    setTogglingId(rule.id);
    try {
      const saved = await updateProjectRule(rule.id, {
        enabled: nextEnabled,
        subject_kinds: rule.subject_kinds,
        conditions: rule.conditions,
        project_id: rule.project_id,
        ...(rule.node_key ? { node_key: rule.node_key } : {}),
        ...(rule.note ? { note: rule.note } : {}),
      });
      setRuleset(saved);
      setStaleRevision(false);
      void refreshConflicts();
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setTogglingId(null);
    }
  };

  const handleDelete = async () => {
    if (!deletingRule || deleting || staleRevision) return;
    setDeleting(true);
    try {
      const saved = await deleteProjectRule(deletingRule.rule.id);
      setRuleset(saved);
      setDeletingRule(null);
      setStaleRevision(false);
      toast(t("projects.rules_deleted_toast"), "ok");
      void refreshConflicts();
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setDeleting(false);
    }
  };

  const openCreate = () => {
    if (staleRevision) return;
    setEditingRule(null);
    setDefaultProjectId(undefined);
    setFormOpen(true);
  };

  const openEdit = (rule: ProjectRule) => {
    if (staleRevision) return;
    setEditingRule(rule);
    setDefaultProjectId(undefined);
    setFormOpen(true);
  };

  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <header className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-line px-3 sm:px-5">
        <div className="flex min-w-0 items-center gap-2">
          <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
          <h1 className="truncate text-[14px] font-semibold text-ink">{t("projects.title")}</h1>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          <Button
            tone={testOpen ? "secondary" : "quiet"}
            size="sm"
            icon="play"
            aria-pressed={testOpen}
            className="whitespace-nowrap"
            onClick={() => setTestOpen((v) => !v)}
            testId="rules-test-toggle"
          >
            {t("projects.test_toggle")}
          </Button>
          <Button
            tone="primary"
            size="sm"
            icon="plus"
            disabled={staleRevision}
            className="whitespace-nowrap"
            onClick={openCreate}
            testId="rules-new-button"
          >
            {t("projects.rules_new_button")}
          </Button>
        </div>
      </header>

      <ProjectsTopTabs active="rules" />

      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div className="mx-auto max-w-[820px] space-y-5 px-4 py-6 sm:px-6">
          <p className="text-[13px] leading-relaxed text-ink-2">{t("projects.rules_intro")}</p>

          {staleRevision && (
            <div
              role="alert"
              data-rules-stale-banner
              className="flex flex-wrap items-center justify-between gap-3 rounded-card bg-orange-tint px-4 py-3 text-[13px] text-orange shadow-hairline"
            >
              <div className="flex min-w-0 flex-1 items-start gap-2">
                <Icon name="warning" size={16} className="mt-0.5 shrink-0" />
                <span className="leading-snug">{t("projects.rules_stale_revision")}</span>
              </div>
              <Button size="sm" tone="secondary" icon="retry" onClick={() => void load()} testId="rules-reload-button">
                {t("projects.rules_reload_action")}
              </Button>
            </div>
          )}

          {error && !ruleset ? (
            <ListError text={t("projects.rules_load_failed", { error })} onRetry={() => void load()} />
          ) : ruleset === null ? (
            <div className="py-12">
              <Loading />
            </div>
          ) : (
            <>
              {error && <ListError text={t("projects.rules_load_failed", { error })} onRetry={() => void load()} />}

              {rules.length === 0 ? (
                <div className="rounded-card bg-surface shadow-card">
                  <Empty
                    icon="sliders"
                    title={t("projects.rules_empty_title")}
                    action={
                      <Button tone="primary" icon="plus" className="whitespace-nowrap" onClick={openCreate}>
                        {t("projects.rules_new_button")}
                      </Button>
                    }
                  >
                    {t("projects.rules_empty_body")}
                  </Empty>
                </div>
              ) : (
                <ol
                  aria-label={t("projects.tab_rules")}
                  data-rules-list
                  className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card"
                >
                  {rules.map((rule, index) => {
                    const number = index + 1;
                    const target = projectById.get(rule.project_id);
                    const targetRoute = projectRoute(rule.project_id);
                    const ruleWarnings = warningsByRule.get(rule.id) ?? [];
                    const summary = formatRuleSummary(rule.conditions, machineName);
                    const rowBusy = staleRevision || reordering || togglingId === rule.id;

                    return (
                      <li
                        key={rule.id}
                        data-rule-row={rule.id}
                        draggable={!rowBusy}
                        onDragStart={(e) => {
                          if (rowBusy) return;
                          setDraggingId(rule.id);
                          e.dataTransfer.effectAllowed = "move";
                          e.dataTransfer.setData("text/plain", rule.id);
                        }}
                        onDragOver={(e) => {
                          if (!draggingId) return;
                          e.preventDefault();
                          setDragOverId(rule.id);
                        }}
                        onDragLeave={() => setDragOverId((cur) => (cur === rule.id ? null : cur))}
                        onDrop={(e) => {
                          e.preventDefault();
                          const fromIdx = rules.findIndex((r) => r.id === draggingId);
                          setDraggingId(null);
                          setDragOverId(null);
                          if (fromIdx >= 0 && fromIdx !== index) {
                            void commitReorder(fromIdx, index);
                          }
                        }}
                        onDragEnd={() => {
                          setDraggingId(null);
                          setDragOverId(null);
                        }}
                        className={cx(
                          "px-4 py-3.5 transition-colors hover:bg-hover/50",
                          draggingId === rule.id && "opacity-50",
                          dragOverId === rule.id && draggingId !== rule.id && "shadow-[inset_0_2px_0_var(--accent)]",
                        )}
                      >
                        <div className="flex flex-wrap items-start gap-x-3 gap-y-2.5">
                          {/* Drag handle + priority number + enabled switch */}
                          <div className="flex shrink-0 items-center gap-2 pt-0.5">
                            <span
                              aria-hidden
                              title={t("projects.rules_drag_handle")}
                              className="cursor-grab text-ink-3 active:cursor-grabbing"
                            >
                              <Icon name="grip" size={14} />
                            </span>
                            <span
                              data-rule-number
                              className="inline-flex h-6 min-w-6 items-center justify-center rounded-full bg-field px-1.5 font-mono text-[11.5px] font-semibold tabular-nums text-ink-2"
                            >
                              #{number}
                            </span>
                            <Switch
                              checked={rule.enabled}
                              disabled={rowBusy}
                              label={t("projects.rules_toggle_enabled", { number })}
                              onChange={(next) => void handleToggleEnabled(rule, next)}
                            />
                          </div>

                          {/* Reorder & edit/delete actions: top-right on phone, trailing column on desktop */}
                          <div className="ml-auto flex shrink-0 items-center gap-0.5 sm:order-last">
                            <IconButton
                              icon="up"
                              label={t("projects.rules_move_up", { number })}
                              disabled={index === 0 || rowBusy}
                              onClick={() => void commitReorder(index, index - 1)}
                              size={28}
                              iconSize={13}
                            />
                            <IconButton
                              icon="arrowDown"
                              label={t("projects.rules_move_down", { number })}
                              disabled={index === rules.length - 1 || rowBusy}
                              onClick={() => void commitReorder(index, index + 1)}
                              size={28}
                              iconSize={13}
                            />
                            <IconButton
                              icon="pencil"
                              label={t("projects.rules_edit_aria", { number })}
                              disabled={rowBusy}
                              onClick={() => openEdit(rule)}
                              size={28}
                              iconSize={13}
                            />
                            <IconButton
                              icon="trash"
                              label={t("projects.rules_delete_aria", { number })}
                              disabled={rowBusy}
                              onClick={() => setDeletingRule({ rule, number })}
                              size={28}
                              iconSize={13}
                            />
                          </div>

                          {/* Rule details: full width below controls on phone, middle flex column on desktop */}
                          <div className={cx("min-w-0 flex-1 space-y-1.5 max-sm:basis-full", !rule.enabled && "opacity-60")}>
                            <div className="flex flex-wrap items-center gap-1.5">
                              <a
                                href={href(targetRoute)}
                                onClick={(e) => onLinkClick(e, targetRoute)}
                                data-rule-target={rule.project_id}
                                className="touch-hit inline-flex items-center gap-1 rounded-full bg-accent-tint px-2.5 py-0.5 text-[12px] font-medium text-accent-ink transition-colors hover:bg-hover-2"
                              >
                                <Icon name="folder" size={11} />
                                <span>{target?.name ?? rule.project_id}</span>
                              </a>
                              {rule.subject_kinds.map((kind) => (
                                <Tag key={kind} tone="neutral">
                                  {subjectKindLabel(kind)}
                                </Tag>
                              ))}
                              {!rule.enabled && <Pill>{t("projects.rules_disabled_badge")}</Pill>}
                            </div>

                            <p data-rule-summary className="break-words text-[13px] leading-snug text-ink">
                              {summary}
                            </p>

                            {rule.note && (
                              <p className="break-words text-[12px] leading-relaxed text-ink-3">{rule.note}</p>
                            )}

                            {ruleWarnings.length > 0 && (
                              <div className="flex flex-wrap gap-1.5 pt-0.5">
                                {ruleWarnings.map((w, wi) => (
                                  <span
                                    key={`${w.reason}-${wi}`}
                                    data-rule-warning={w.reason}
                                    className="inline-flex items-center gap-1 rounded-control bg-orange-tint px-2 py-0.5 text-[11.5px] font-medium text-orange"
                                  >
                                    <Icon name="warning" size={12} className="shrink-0" />
                                    <span>{formatRuleWarning(w, rules)}</span>
                                  </span>
                                ))}
                              </div>
                            )}
                          </div>
                        </div>
                      </li>
                    );
                  })}
                </ol>
              )}

              {testOpen && (
                <RuleTestPanel
                  rules={rules}
                  projects={projects}
                  machinesOverride={initialData?.machines}
                  initialMode={initialData?.testMode}
                  initialResult={initialData?.testResult ?? null}
                  staticMode={Boolean(initialData)}
                />
              )}
            </>
          )}
        </div>
      </div>

      <RuleFormDialog
        open={formOpen}
        onClose={() => setFormOpen(false)}
        existing={editingRule}
        projects={projects}
        defaultProjectId={defaultProjectId}
        machinesOverride={initialData?.machines}
        onSaved={(saved) => {
          setRuleset(saved);
          setStaleRevision(false);
          void refreshConflicts();
        }}
      />

      <Dialog
        open={Boolean(deletingRule)}
        onClose={() => !deleting && setDeletingRule(null)}
        title={t("projects.rules_delete_title", { number: deletingRule?.number ?? 0 })}
        width={420}
        footer={
          <>
            <Button tone="quiet" onClick={() => setDeletingRule(null)} disabled={deleting}>
              {t("common.cancel")}
            </Button>
            <Button tone="danger" busy={deleting} onClick={() => void handleDelete()} testId="rule-delete-confirm">
              {t("projects.rules_delete_confirm")}
            </Button>
          </>
        }
      >
        <div className="space-y-2 text-[13px] leading-relaxed text-ink-2">
          {deletingRule && (
            <p className="rounded-control bg-inset px-3 py-2 text-ink shadow-hairline">
              {formatRuleSummary(deletingRule.rule.conditions, machineName)}
            </p>
          )}
          <p>{t("projects.rules_delete_body")}</p>
        </div>
      </Dialog>
    </div>
  );
}
