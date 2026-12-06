// Interactive rule-test panel for the global Projects ruleset (POST /api/v1/project-rules/test).
// Lets the owner pick an existing session / to-do / Inbox item or paste sample attributes,
// then displays the resulting project and each evaluated rule's matched / why-not explanation.
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { sessionTitle } from "../../lib/format";
import { reloadInbox, useInbox } from "../../lib/inbox";
import { sameManager, useShownManager } from "../../lib/manager-choice";
import {
  ruleValidationMessage,
  testProjectRules,
  type ProjectRecord,
  type ProjectRule,
  type ProjectRuleTestInput,
  type ProjectRuleTestResult,
  type ProjectSubjectKind,
} from "../../lib/projects";
import { href, onLinkClick } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { Machine } from "../../lib/types";
import { Button, cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Field, inputClass, Segmented } from "../../views/assistant/parts";
import { Pill } from "../../views/settings/SettingsParts";
import { projectRoute } from "./ProjectsTabs";
import { conditionNameLabel, resolveMachineLabel, subjectKindLabel } from "./ProjectsTabs";

type TestMode = "item" | "attributes";

interface PickOption {
  id: string;
  label: string;
}

function splitList(raw: string): string[] {
  return raw
    .split(/[,，\n]/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function RuleTestPanel({
  rules,
  projects,
  machinesOverride,
  initialMode = "item",
  initialResult = null,
  staticMode = false,
}: {
  rules: readonly ProjectRule[];
  projects: readonly ProjectRecord[];
  machinesOverride?: readonly Machine[];
  initialMode?: TestMode;
  initialResult?: ProjectRuleTestResult | null;
  /** Skips background inbox fetch in deterministic showcase/test snapshots. */
  staticMode?: boolean;
}) {
  const [mode, setMode] = useState<TestMode>(initialMode);
  const [subjectKind, setSubjectKind] = useState<ProjectSubjectKind>("session");
  const [subjectId, setSubjectId] = useState("");
  const [attrKind, setAttrKind] = useState<ProjectSubjectKind>("session");
  const [attrMachine, setAttrMachine] = useState("");
  const [attrFolder, setAttrFolder] = useState("");
  const [attrRepos, setAttrRepos] = useState("");
  const [attrTitle, setAttrTitle] = useState("");
  const [attrSummary, setAttrSummary] = useState("");
  const [attrChannels, setAttrChannels] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [result, setResult] = useState<ProjectRuleTestResult | null>(initialResult);

  const storeMachines = useStore((s) => s.machines);
  const sessionsByMachine = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const todos = useStore((s) => s.todos);
  const inboxItems = useInbox((s) => s.items);
  const inboxLoaded = useInbox((s) => s.loaded);
  const manager = useShownManager();

  const machines = machinesOverride ?? storeMachines;

  useEffect(() => {
    if (!staticMode && mode === "item" && subjectKind === "inbox_item" && !inboxLoaded) {
      void reloadInbox();
    }
  }, [staticMode, mode, subjectKind, inboxLoaded]);

  const itemOptions = useMemo<PickOption[]>(() => {
    if (subjectKind === "session") {
      const seen = new Set<string>();
      const out: PickOption[] = [];
      const add = (mid: string, sid: string, label: string) => {
        if (!mid || !sid) return;
        const id = JSON.stringify([mid, sid]);
        if (seen.has(id)) return;
        seen.add(id);
        out.push({ id, label });
      };
      for (const [mid, list] of Object.entries(sessionsByMachine)) {
        for (const s of list) {
          add(mid, s.session_id, `${sessionTitle(s)} · ${resolveMachineLabel(mid, machines)}`);
        }
      }
      for (const s of sessionSummaries) {
        if (s.machine_id) {
          add(s.machine_id, s.session_id, `${sessionTitle(s)} · ${resolveMachineLabel(s.machine_id, machines)}`);
        }
      }
      return out;
    }
    if (subjectKind === "todo") {
      return todos
        .filter((td) => sameManager(td.manager, manager))
        .map((td) => ({ id: td.id, label: td.title || td.id }));
    }
    return inboxItems
      .filter((it) => sameManager(it.manager, manager))
      .map((it) => ({ id: it.id, label: it.title || it.id }));
  }, [subjectKind, sessionsByMachine, sessionSummaries, machines, todos, inboxItems, manager]);

  const projectById = useMemo(() => new Map(projects.map((p) => [p.id, p])), [projects]);
  const ruleIndexById = useMemo(() => new Map(rules.map((r, i) => [r.id, i + 1])), [rules]);
  const ruleById = useMemo(() => new Map(rules.map((r) => [r.id, r])), [rules]);

  const runTest = async (e?: React.FormEvent) => {
    e?.preventDefault();
    if (busy) return;
    setError("");
    let payload: ProjectRuleTestInput;
    if (mode === "item") {
      const id = subjectId.trim();
      if (!id) {
        setError(t("projects.rule_err_invalid_subject"));
        return;
      }
      payload = { subject_kind: subjectKind, subject_id: id };
    } else {
      const repos = splitList(attrRepos);
      const channels = splitList(attrChannels);
      payload = {
        attributes: {
          kind: attrKind,
          ...(attrMachine.trim() ? { machine_id: attrMachine.trim() } : {}),
          ...(attrFolder.trim() ? { folder: attrFolder.trim() } : {}),
          ...(repos.length > 0 ? { repos } : {}),
          ...(attrTitle.trim() ? { title: attrTitle.trim() } : {}),
          ...(attrSummary.trim() ? { summary: attrSummary.trim() } : {}),
          ...(channels.length > 0 ? { channels } : {}),
        },
      };
    }

    setBusy(true);
    try {
      const res = await testProjectRules(payload);
      setResult(res);
    } catch (err) {
      setError(ruleValidationMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const matchedRuleNumber = result?.matched_rule ? ruleIndexById.get(result.matched_rule.id) : undefined;
  const effectiveProject = result?.effective_project?.project_id
    ? projectById.get(result.effective_project.project_id)
    : undefined;

  return (
    <section
      aria-label={t("projects.test_title")}
      data-rule-test-panel
      className="rounded-card bg-surface p-4 shadow-card sm:p-5"
    >
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="min-w-0 flex-1">
          <h2 className="text-[14px] font-semibold text-ink">{t("projects.test_title")}</h2>
          <p className="mt-0.5 text-[12px] leading-relaxed text-ink-3">{t("projects.test_hint")}</p>
        </div>
        <Segmented<TestMode>
          label={t("projects.test_mode_label")}
          value={mode}
          onChange={(next) => {
            setMode(next);
            setError("");
          }}
          compact
          options={[
            { v: "item", label: t("projects.test_mode_item") },
            { v: "attributes", label: t("projects.test_mode_attrs") },
          ]}
        />
      </div>

      <form onSubmit={(e) => void runTest(e)} className="mt-4 space-y-3">
        {mode === "item" ? (
          <div className="space-y-3">
            <Segmented<ProjectSubjectKind>
              label={t("projects.rule_field_kinds")}
              value={subjectKind}
              onChange={(next) => {
                setSubjectKind(next);
                setSubjectId("");
                setError("");
              }}
              compact
              options={[
                { v: "session", label: subjectKindLabel("session") },
                { v: "todo", label: subjectKindLabel("todo") },
                { v: "inbox_item", label: subjectKindLabel("inbox_item") },
              ]}
            />
            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
              <Field label={t("projects.test_pick_item")}>
                <select
                  value={itemOptions.some((o) => o.id === subjectId) ? subjectId : ""}
                  onChange={(e) => setSubjectId(e.target.value)}
                  data-test-item-select
                  className={inputClass}
                >
                  <option value="">{t("projects.test_pick_item_placeholder")}</option>
                  {itemOptions.map((o) => (
                    <option key={o.id} value={o.id}>
                      {o.label}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label={t("projects.test_item_id_placeholder")}>
                <input
                  value={subjectId}
                  onChange={(e) => setSubjectId(e.target.value)}
                  placeholder={t("projects.test_item_id_placeholder")}
                  data-test-item-id
                  spellCheck={false}
                  className={cx(inputClass, "font-mono text-[12.5px]")}
                />
              </Field>
            </div>
          </div>
        ) : (
          <div className="space-y-3">
            <Segmented<ProjectSubjectKind>
              label={t("projects.rule_field_kinds")}
              value={attrKind}
              onChange={setAttrKind}
              compact
              options={[
                { v: "session", label: subjectKindLabel("session") },
                { v: "todo", label: subjectKindLabel("todo") },
                { v: "inbox_item", label: subjectKindLabel("inbox_item") },
              ]}
            />
            <div className="grid grid-cols-1 gap-2.5 sm:grid-cols-2">
              <Field label={t("projects.test_attr_machine")}>
                <select
                  value={attrMachine}
                  onChange={(e) => setAttrMachine(e.target.value)}
                  data-test-attr="machine_id"
                  className={inputClass}
                >
                  <option value="">{t("projects.test_attr_machine_none")}</option>
                  {machines.map((m) => (
                    <option key={m.id} value={m.id}>
                      {resolveMachineLabel(m.id, machines)}
                    </option>
                  ))}
                </select>
              </Field>
              <Field label={t("projects.test_attr_folder")}>
                <input
                  value={attrFolder}
                  onChange={(e) => setAttrFolder(e.target.value)}
                  placeholder={t("projects.test_attr_folder_placeholder")}
                  data-test-attr="folder"
                  spellCheck={false}
                  className={cx(inputClass, "font-mono text-[12.5px]")}
                />
              </Field>
              <Field label={t("projects.test_attr_repos")}>
                <input
                  value={attrRepos}
                  onChange={(e) => setAttrRepos(e.target.value)}
                  placeholder={t("projects.test_attr_repos_placeholder")}
                  data-test-attr="repos"
                  spellCheck={false}
                  className={cx(inputClass, "font-mono text-[12.5px]")}
                />
              </Field>
              <Field label={t("projects.test_attr_channels")}>
                <input
                  value={attrChannels}
                  onChange={(e) => setAttrChannels(e.target.value)}
                  placeholder={t("projects.test_attr_channels_placeholder")}
                  data-test-attr="channels"
                  spellCheck={false}
                  className={cx(inputClass, "font-mono text-[12.5px]")}
                />
              </Field>
              <Field label={t("projects.test_attr_title")}>
                <input
                  value={attrTitle}
                  onChange={(e) => setAttrTitle(e.target.value)}
                  placeholder={t("projects.test_attr_title_placeholder")}
                  data-test-attr="title"
                  className={inputClass}
                />
              </Field>
              <Field label={t("projects.test_attr_summary")}>
                <input
                  value={attrSummary}
                  onChange={(e) => setAttrSummary(e.target.value)}
                  placeholder={t("projects.test_attr_summary_placeholder")}
                  data-test-attr="summary"
                  className={inputClass}
                />
              </Field>
            </div>
          </div>
        )}

        <div className="flex items-center justify-end gap-2">
          <Button type="submit" tone="primary" size="sm" icon="play" busy={busy} testId="rule-test-run">
            {t("projects.test_run_button")}
          </Button>
        </div>

        {error && (
          <p role="alert" className="rounded-control bg-red-tint px-3 py-2 text-[12.5px] text-red">
            {error}
          </p>
        )}
      </form>

      {result && (
        <div data-rule-test-result className="mt-4 space-y-3 border-t border-line pt-4">
          <div className="text-[12px] font-medium text-ink-3">{t("projects.test_result_heading")}</div>

          {/* Resulting project outcome */}
          <div className="flex flex-wrap items-center gap-2 rounded-control bg-inset px-3.5 py-2.5 shadow-hairline">
            {result.locked ? (
              <>
                <Icon name="lock" size={14} className="shrink-0 text-ink-2" />
                <span className="text-[13px] font-medium text-ink">{t("projects.test_result_locked")}</span>
                {result.effective_project?.project_id && (
                  <Pill tone="accent">
                    {effectiveProject?.name ?? result.effective_project.project_id}
                  </Pill>
                )}
              </>
            ) : result.effective_project?.project_id ? (
              <>
                <Icon name="check" size={14} className="shrink-0 text-green" />
                <span className="text-[13px] font-medium text-ink">
                  {t("projects.test_result_project", {
                    project: effectiveProject?.name ?? result.effective_project.project_id,
                  })}
                </span>
                <a
                  href={href(projectRoute(result.effective_project.project_id))}
                  onClick={(e) => onLinkClick(e, projectRoute(result.effective_project!.project_id))}
                  className="touch-hit inline-flex items-center gap-1 rounded-full bg-green-tint px-2 py-0.5 text-[11.5px] font-medium text-green hover:underline"
                >
                  <Icon name="folder" size={11} />
                  <span>{effectiveProject?.name ?? result.effective_project.project_id}</span>
                </a>
                {matchedRuleNumber !== undefined && (
                  <Pill tone="green">{t("projects.test_result_matched_by", { number: matchedRuleNumber })}</Pill>
                )}
              </>
            ) : result.effective_project?.path === "held_out" ? (
              <>
                <Icon name="minus" size={14} className="shrink-0 text-ink-3" />
                <span className="text-[13px] text-ink-2">{t("projects.test_result_held_out")}</span>
              </>
            ) : (
              <>
                <Icon name="inbox" size={14} className="shrink-0 text-ink-3" />
                <span className="text-[13px] text-ink-2">{t("projects.test_result_unsorted")}</span>
              </>
            )}
          </div>

          {/* Per-rule trace */}
          {result.evaluated.length > 0 && (
            <ol className="divide-y divide-line overflow-hidden rounded-control bg-inset shadow-hairline">
              {result.evaluated.map((ev) => {
                const num = ruleIndexById.get(ev.rule_id);
                const rule = ruleById.get(ev.rule_id);
                const targetName = rule ? (projectById.get(rule.project_id)?.name ?? rule.project_id) : "";
                const condText =
                  ev.conditions && ev.conditions.length > 0
                    ? ev.conditions.map(conditionNameLabel).join(t("projects.rule_summary_sep"))
                    : "";
                return (
                  <li
                    key={ev.rule_id}
                    data-test-eval={ev.rule_id}
                    className="flex flex-wrap items-start gap-2.5 px-3 py-2.5 text-[12.5px]"
                  >
                    <span className="inline-flex h-5 min-w-6 shrink-0 items-center justify-center rounded-full bg-surface px-1.5 font-mono text-[11px] font-medium tabular-nums text-ink-2 shadow-hairline">
                      {num !== undefined ? `#${num}` : ev.rule_id}
                    </span>
                    <div className="min-w-0 flex-1">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Pill tone={ev.matched ? "green" : undefined}>
                          {t(ev.matched ? "projects.test_eval_matched" : "projects.test_eval_skipped")}
                        </Pill>
                        {targetName && <span className="font-medium text-ink">{targetName}</span>}
                        <span className="text-ink-2">{ev.message || ev.reason}</span>
                      </div>
                      {condText && (
                        <div className="mt-1 text-[11.5px] text-ink-3">
                          {t(
                            ev.matched
                              ? "projects.test_eval_conditions_matched"
                              : "projects.test_eval_conditions_missed",
                            { conditions: condText },
                          )}
                        </div>
                      )}
                    </div>
                  </li>
                );
              })}
            </ol>
          )}
        </div>
      )}
    </section>
  );
}
