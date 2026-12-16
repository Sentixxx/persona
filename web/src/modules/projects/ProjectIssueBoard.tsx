// The project page's main view: project → Issue, each Issue in one of four states (waiting for pickup, in progress,
// needs you, delivered) with its latest progress line and active Agents; the sessions behind an Issue stay folded
// until asked for. The hub computes the states and counts (GET /projects/{id}/board); this view only draws them.
import { useCallback, useEffect, useRef, useState, type FormEvent } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { href, navigate, onLinkClick, type Route } from "../../lib/router";
import { Button, cx, IconButton, Loading, Switch, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ListError } from "../../ui/ListError";
import { Empty, inputClass, Tag } from "../../views/assistant/parts";
import {
  BOARD_DONE_LIMIT,
  BOARD_DONE_LIMIT_MAX,
  BOARD_LANES,
  createBoardIssue,
  getIntakeSettings,
  getIssueRuns,
  getProjectBoard,
  saveIntakeSettings,
  type BoardIssue,
  type BoardLane,
  type IntakeSettingsResponse,
  type IssueRun,
  type ProjectBoard,
} from "./project-board-api";

export type BoardFilter = "all" | BoardLane;

const DONE_STEP = 50;

export function laneLabel(lane: BoardLane): string {
  switch (lane) {
    case "intake":
      return t("projects.board_lane_intake");
    case "in_progress":
      return t("projects.board_lane_in_progress");
    case "needs_user":
      return t("projects.board_lane_needs_user");
    case "done":
      return t("projects.board_lane_done");
  }
}

function laneTone(lane: BoardLane): "neutral" | "accent" | "orange" | "green" {
  switch (lane) {
    case "intake":
      return "neutral";
    case "in_progress":
      return "accent";
    case "needs_user":
      return "orange";
    case "done":
      return "green";
  }
}

const todoRoute = (id: string): Route => ({ name: "todos", id });
const sessionRoute = (run: IssueRun): Route => ({ name: "session", mid: run.machine_id, sid: run.session_id });

export function ProjectIssueBoard({ projectId, canEdit }: { projectId: string; canEdit: boolean }) {
  const [board, setBoard] = useState<ProjectBoard | null>(null);
  const [error, setError] = useState("");
  const [doneLimit, setDoneLimit] = useState(BOARD_DONE_LIMIT);
  const [filter, setFilter] = useState<BoardFilter>("all");
  const [intake, setIntake] = useState<IntakeSettingsResponse | null>(null);
  const [savingIntake, setSavingIntake] = useState(false);
  const [runs, setRuns] = useState<Record<string, IssueRun[]> | null>(null);
  const [runsState, setRunsState] = useState<"idle" | "loading" | "error">("idle");
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  const seq = useRef(0);

  const load = useCallback(async () => {
    const mine = ++seq.current;
    try {
      const next = await getProjectBoard(projectId, { doneLimit });
      if (mine !== seq.current) return;
      setBoard(next);
      setError("");
    } catch (err) {
      if (mine !== seq.current) return;
      setError(errorText(err));
    }
  }, [projectId, doneLimit]);

  useEffect(() => {
    void load();
  }, [load]);

  useEffect(() => {
    let live = true;
    getIntakeSettings()
      .then((res) => {
        if (live && res?.effective) setIntake(res);
      })
      .catch(() => {
        // The switch stays hidden when the settings cannot be read.
      });
    return () => {
      live = false;
    };
  }, []);

  const loadRuns = useCallback(async () => {
    setRunsState("loading");
    try {
      setRuns(await getIssueRuns(projectId));
      setRunsState("idle");
    } catch {
      setRunsState("error");
    }
  }, [projectId]);

  const toggleExpanded = (id: string) => {
    setExpanded((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
    if (!runs && runsState !== "loading") void loadRuns();
  };

  const toggleIntake = async (on: boolean) => {
    if (!intake) return;
    setSavingIntake(true);
    try {
      const saved = await saveIntakeSettings({ ...intake.settings, disabled: !on });
      setIntake(saved);
      toast(t(on ? "projects.board_intake_enabled" : "projects.board_intake_disabled"), "ok");
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setSavingIntake(false);
    }
  };

  if (error && !board) {
    return <ListError text={error} onRetry={() => void load()} />;
  }
  if (!board) {
    return (
      <div className="py-10">
        <Loading />
      </div>
    );
  }

  const total = board.counts.open + board.counts.done;
  const issues = filter === "all" ? board.issues : board.issues.filter((i) => i.lane === filter);
  const hidden = board.done_hidden ?? 0;
  const canShowMoreDone = hidden > 0 && (filter === "all" || filter === "done") && doneLimit < BOARD_DONE_LIMIT_MAX;

  return (
    <div className="space-y-3" data-project-board>
      {canEdit && <QuickAdd projectId={projectId} onAdded={() => void load()} />}

      <div className="flex flex-wrap items-center justify-between gap-2">
        <div role="group" aria-label={t("projects.board_filter_aria")} className="flex flex-wrap items-center gap-1.5">
          <FilterChip
            filter="all"
            label={t("projects.board_filter_all")}
            count={total}
            selected={filter === "all"}
            onSelect={setFilter}
          />
          {BOARD_LANES.map((lane) => (
            <FilterChip
              key={lane}
              filter={lane}
              label={laneLabel(lane)}
              count={board.counts[lane]}
              selected={filter === lane}
              highlight={lane === "needs_user" && board.counts.needs_user > 0}
              onSelect={setFilter}
            />
          ))}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {intake && (
            <label className="inline-flex items-center gap-2 text-[12px] text-ink-2" data-board-intake>
              <span title={t("projects.board_intake_hint", { minutes: intake.effective.interval_minutes })}>
                {t("projects.board_intake_toggle")}
              </span>
              <Switch
                on={intake.effective.enabled}
                onChange={(on) => void toggleIntake(on)}
                disabled={savingIntake}
                label={t("projects.board_intake_toggle")}
              />
            </label>
          )}
          <IconButton icon="retry" label={t("projects.board_refresh")} onClick={() => void load()} />
        </div>
      </div>

      {total === 0 ? (
        <div className="rounded-card bg-surface shadow-card">
          <Empty icon="todo" title={t("projects.board_empty_title")}>
            {t("projects.board_empty_body")}
          </Empty>
        </div>
      ) : issues.length === 0 ? (
        <p className="rounded-card bg-surface px-4 py-6 text-center text-[12.5px] text-ink-3 shadow-card" data-board-filter-empty>
          {t("projects.board_filter_empty")}
        </p>
      ) : (
        <section aria-label={t("projects.tab_issues")} data-board-issues className="overflow-hidden rounded-card bg-surface shadow-card">
          <ul className="divide-y divide-line">
            {issues.map((issue) => (
              <IssueCard
                key={issue.id}
                issue={issue}
                open={expanded.has(issue.id)}
                runs={runs?.[issue.id]}
                runsState={runsState}
                onToggle={() => toggleExpanded(issue.id)}
                onRetryRuns={() => void loadRuns()}
              />
            ))}
          </ul>
          {canShowMoreDone && (
            <div className="border-t border-line px-4 py-2">
              <Button
                size="sm"
                tone="quiet"
                onClick={() => setDoneLimit((n) => Math.min(BOARD_DONE_LIMIT_MAX, n + DONE_STEP))}
                testId="board-show-more-done"
              >
                {t("projects.board_show_more_done", { count: Math.min(hidden, DONE_STEP) })}
              </Button>
            </div>
          )}
        </section>
      )}
    </div>
  );
}

function FilterChip({
  filter,
  label,
  count,
  selected,
  highlight,
  onSelect,
}: {
  filter: BoardFilter;
  label: string;
  count: number;
  selected: boolean;
  highlight?: boolean;
  onSelect: (f: BoardFilter) => void;
}) {
  return (
    <button
      type="button"
      aria-pressed={selected}
      data-board-filter={filter}
      data-highlight={highlight ? "true" : undefined}
      onClick={() => onSelect(selected && filter !== "all" ? "all" : filter)}
      className={cx(
        "touch-hit inline-flex h-7 items-center gap-1.5 whitespace-nowrap rounded-full px-2.5 text-[12px] font-medium transition-colors focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent",
        selected
          ? highlight
            ? "bg-orange text-white"
            : "bg-ink text-page"
          : highlight
            ? "bg-orange-tint text-orange hover:bg-hover-2"
            : "bg-field text-ink-2 hover:bg-hover-2",
      )}
    >
      {highlight && <Icon name="hand" size={12} />}
      <span>{label}</span>
      <span className="tabular-nums opacity-80">{count}</span>
    </button>
  );
}

function QuickAdd({ projectId, onAdded }: { projectId: string; onAdded: () => void }) {
  const [title, setTitle] = useState("");
  const [busy, setBusy] = useState(false);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const text = title.trim();
    if (!text || busy) return;
    setBusy(true);
    try {
      await createBoardIssue(projectId, text);
      setTitle("");
      toast(t("projects.board_quick_add_done"), "ok");
      onAdded();
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <form
      onSubmit={(e) => void submit(e)}
      data-board-quick-add
      className="flex flex-col gap-2 rounded-card bg-surface p-3 shadow-card sm:flex-row sm:items-center"
    >
      <input
        type="text"
        value={title}
        onChange={(e) => setTitle(e.target.value)}
        placeholder={t("projects.board_quick_add_placeholder")}
        aria-label={t("projects.board_quick_add_label")}
        data-board-quick-add-title
        className={cx(inputClass, "sm:flex-1")}
        maxLength={300}
      />
      <Button type="submit" tone="primary" icon="plus" busy={busy} disabled={!title.trim()} testId="board-quick-add-submit">
        {t("projects.board_quick_add_submit")}
      </Button>
    </form>
  );
}

function IssueCard({
  issue,
  open,
  runs,
  runsState,
  onToggle,
  onRetryRuns,
}: {
  issue: BoardIssue;
  open: boolean;
  runs: IssueRun[] | undefined;
  runsState: "idle" | "loading" | "error";
  onToggle: () => void;
  onRetryRuns: () => void;
}) {
  const to = todoRoute(issue.id);
  const needsUser = issue.lane === "needs_user";
  const dormant = issue.agents.dormant_count ?? 0;
  const panelId = `board-sessions-${issue.id}`;
  return (
    <li
      data-board-issue={issue.id}
      data-lane={issue.lane}
      className={cx("relative px-4 py-3", needsUser && "bg-orange-tint/40")}
    >
      {needsUser && <span aria-hidden className="absolute top-2 bottom-2 left-0 w-[3px] rounded-r-full bg-orange" />}
      <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
        <Tag tone={laneTone(issue.lane)}>{laneLabel(issue.lane)}</Tag>
        <a
          href={href(to)}
          onClick={(e) => onLinkClick(e, to)}
          title={issue.title}
          className="min-w-0 max-w-full flex-1 truncate text-[13px] font-medium text-ink decoration-ink-3/50 underline-offset-[3px] hover:text-accent-ink hover:underline"
        >
          {issue.title}
        </a>
        {issue.agents.count > 0 && (
          <span
            className="inline-flex max-w-full items-center gap-1 rounded-full bg-accent-tint px-2 py-0.5 text-[11px] font-medium text-accent-ink"
            title={issue.agents.labels.join(", ")}
            data-board-agents
          >
            <Icon name="agent" size={11} className="shrink-0" />
            <span className="tabular-nums">{t("projects.board_agents", { count: issue.agents.count })}</span>
            {issue.agents.labels.length > 0 && (
              <span className="truncate font-normal max-sm:hidden">· {issue.agents.labels.join(", ")}</span>
            )}
          </span>
        )}
      </div>
      {issue.summary && (
        <p className="mt-1 line-clamp-2 text-[12.5px] leading-snug text-ink-2" data-board-summary>
          {issue.summary}
        </p>
      )}
      <div className="mt-2 flex flex-wrap items-center gap-2">
        {needsUser && (
          <Button size="sm" tone="primary" icon="hand" onClick={() => navigate(to)} testId={`board-decide-${issue.id}`}>
            {t("projects.board_decide")}
          </Button>
        )}
        <Button size="sm" tone="quiet" icon={open ? "chevron" : "chevronRight"} expanded={open} aria-controls={panelId} onClick={onToggle} testId={`board-sessions-toggle-${issue.id}`}>
          {t(open ? "projects.board_details_hide" : "projects.board_details_show")}
          {dormant > 0 && !open ? ` · ${t("projects.board_details_dormant", { count: dormant })}` : ""}
        </Button>
        {issue.pr_url && (
          <a
            href={issue.pr_url}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex h-7 items-center gap-1 rounded-control px-2 text-[12px] font-medium text-ink-2 hover:bg-hover hover:text-ink"
          >
            <Icon name="pullRequest" size={12} />
            <span>{t("projects.board_pr_link")}</span>
          </a>
        )}
      </div>
      {open && (
        <div id={panelId} data-board-sessions={issue.id} className="mt-2 rounded-control bg-inset px-3 py-2 shadow-hairline">
          {issue.stage && <p className="mb-1 text-[12px] text-ink-3">{t("projects.board_stage", { stage: issue.stage })}</p>}
          <SessionList runs={runs} state={runsState} fallback={issue.agents.labels} onRetry={onRetryRuns} />
        </div>
      )}
    </li>
  );
}

function SessionList({
  runs,
  state,
  fallback,
  onRetry,
}: {
  runs: IssueRun[] | undefined;
  state: "idle" | "loading" | "error";
  fallback: string[];
  onRetry: () => void;
}) {
  if (!runs && state === "loading") return <p className="text-[12px] text-ink-3">{t("projects.board_details_loading")}</p>;
  if (!runs && state === "error") {
    return (
      <p className="flex flex-wrap items-center gap-2 text-[12px] text-ink-3">
        <span>{t("projects.board_details_failed")}</span>
        <Button size="sm" tone="quiet" icon="retry" onClick={onRetry}>
          {t("projects.board_refresh")}
        </Button>
      </p>
    );
  }
  const list = runs ?? [];
  if (list.length === 0) {
    if (fallback.length > 0) {
      return (
        <ul className="space-y-0.5 text-[12px] text-ink-2">
          {fallback.map((label) => (
            <li key={label}>{label}</li>
          ))}
        </ul>
      );
    }
    return <p className="text-[12px] text-ink-3">{t("projects.board_details_none")}</p>;
  }
  const ordered = [...list].sort((a, b) => Number(b.active) - Number(a.active));
  return (
    <ul className="space-y-1">
      {ordered.map((run) => {
        const to = sessionRoute(run);
        return (
          <li key={`${run.machine_id}/${run.session_id}`} className={cx("flex min-w-0 items-center gap-2 text-[12px]", !run.active && "opacity-70")}>
            <span aria-hidden className={cx("size-1.5 shrink-0 rounded-full", run.active ? "bg-green" : "bg-ink-3/50")} />
            <a
              href={href(to)}
              onClick={(e) => onLinkClick(e, to)}
              className="min-w-0 flex-1 truncate text-ink-2 hover:text-accent-ink hover:underline"
            >
              {run.title || run.agent || run.session_id}
            </a>
            <span className="shrink-0 text-ink-3">
              {t(run.active ? "projects.board_session_active" : "projects.board_session_ended")}
            </span>
          </li>
        );
      })}
    </ul>
  );
}
