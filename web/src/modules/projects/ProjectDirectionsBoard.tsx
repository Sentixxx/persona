// The project page's Directions view: project → direction → Issue, each Issue in one of four states with its latest
// progress line and active Agents; the sessions behind an Issue stay folded until asked for. The hub computes the
// grouping, states and counts (GET /projects/{id}/board); this view only draws them and sends the owner's edits.
import { useCallback, useEffect, useMemo, useRef, useState, type FormEvent } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { href, navigate, onLinkClick, type Route } from "../../lib/router";
import { Button, cx, Dialog, IconButton, Loading, Switch, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ListError } from "../../ui/ListError";
import { Empty, Field, inputClass, Tag, textareaClass } from "../../views/assistant/parts";
import {
  archiveProjectStream,
  BOARD_DONE_LIMIT,
  BOARD_DONE_LIMIT_MAX,
  BOARD_LANES,
  createBoardIssue,
  createProjectStream,
  getIntakeSettings,
  getIssueRuns,
  getProjectBoard,
  saveIntakeSettings,
  setIssueStream,
  updateProjectStream,
  type BoardGroup,
  type BoardIssue,
  type BoardLane,
  type IntakeSettingsResponse,
  type IssueRun,
  type ProjectBoard,
  type ProjectStream,
} from "./project-board-api";

export type BoardFilter = "all" | BoardLane;

const UNFILED = "";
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

const laneDot: Record<BoardLane, string> = {
  intake: "bg-ink-3/60",
  in_progress: "bg-accent",
  needs_user: "bg-orange",
  done: "bg-green",
};

const todoRoute = (id: string): Route => ({ name: "todos", id });
const sessionRoute = (run: IssueRun): Route => ({ name: "session", mid: run.machine_id, sid: run.session_id });

/** The groups in display order: Unfiled first (new Issues land there), then active directions, then archived ones. */
function orderedGroups(board: ProjectBoard): BoardGroup[] {
  const active = board.streams.filter((g) => g.stream?.status !== "archived");
  const archived = board.streams.filter((g) => g.stream?.status === "archived");
  const unfiled = board.unfiled.issues.length > 0 || board.unfiled.counts.open + board.unfiled.counts.done > 0;
  return [...(unfiled ? [board.unfiled] : []), ...active, ...archived];
}

export function ProjectDirectionsBoard({ projectId, canEdit }: { projectId: string; canEdit: boolean }) {
  const [board, setBoard] = useState<ProjectBoard | null>(null);
  const [error, setError] = useState("");
  const [includeArchived, setIncludeArchived] = useState(false);
  const [doneLimit, setDoneLimit] = useState(BOARD_DONE_LIMIT);
  const [filter, setFilter] = useState<BoardFilter>("all");
  const [intake, setIntake] = useState<IntakeSettingsResponse | null>(null);
  const [savingIntake, setSavingIntake] = useState(false);
  const [runs, setRuns] = useState<Record<string, IssueRun[]> | null>(null);
  const [runsState, setRunsState] = useState<"idle" | "loading" | "error">("idle");
  const [expanded, setExpanded] = useState<ReadonlySet<string>>(() => new Set());
  const [editing, setEditing] = useState<{ stream: ProjectStream | null } | null>(null);
  const [archiving, setArchiving] = useState<ProjectStream | null>(null);
  const [busyIssue, setBusyIssue] = useState<string | null>(null);
  const seq = useRef(0);

  const load = useCallback(async () => {
    const mine = ++seq.current;
    try {
      const next = await getProjectBoard(projectId, { includeArchived, doneLimit });
      if (mine !== seq.current) return;
      setBoard(next);
      setError("");
    } catch (err) {
      if (mine !== seq.current) return;
      setError(errorText(err));
    }
  }, [projectId, includeArchived, doneLimit]);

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

  const activeStreams = useMemo(
    () => (board?.streams ?? []).map((g) => g.stream).filter((s): s is ProjectStream => !!s && s.status === "active"),
    [board],
  );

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

  const moveIssue = async (issue: BoardIssue, streamId: string) => {
    setBusyIssue(issue.id);
    try {
      await setIssueStream(projectId, issue.id, streamId);
      const target = activeStreams.find((s) => s.id === streamId);
      toast(t("projects.board_moved", { name: target?.name ?? t("projects.board_unfiled") }), "ok");
      await load();
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setBusyIssue(null);
    }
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

  const restore = async (stream: ProjectStream) => {
    try {
      await updateProjectStream(projectId, stream.id, { status: "active" });
      await load();
    } catch (err) {
      toast(errorText(err), "error");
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

  const groups = orderedGroups(board);
  const total = board.counts.open + board.counts.done;
  const visible = (issues: BoardIssue[]) => (filter === "all" ? issues : issues.filter((i) => i.lane === filter));
  const shownGroups = filter === "all" ? groups : groups.filter((g) => visible(g.issues).length > 0);
  const hasArchivedShown = board.streams.some((g) => g.stream?.status === "archived");

  return (
    <div className="space-y-3" data-project-board>
      {canEdit && <QuickAdd projectId={projectId} streams={activeStreams} onAdded={() => void load()} />}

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
          {canEdit && (
            <Button size="sm" tone="secondary" icon="plus" testId="board-new-direction" onClick={() => setEditing({ stream: null })}>
              {t("projects.board_new_direction")}
            </Button>
          )}
          <IconButton icon="retry" label={t("projects.board_refresh")} onClick={() => void load()} />
        </div>
      </div>

      {total === 0 && groups.length === 0 ? (
        <div className="rounded-card bg-surface shadow-card">
          <Empty icon="todo" title={t("projects.board_empty_title")}>
            {t("projects.board_empty_body")}
          </Empty>
        </div>
      ) : shownGroups.length === 0 ? (
        <p className="rounded-card bg-surface px-4 py-6 text-center text-[12.5px] text-ink-3 shadow-card" data-board-filter-empty>
          {t("projects.board_filter_empty")}
        </p>
      ) : (
        shownGroups.map((group) => (
          <GroupSection
            key={group.stream?.id ?? "unfiled"}
            group={group}
            issues={visible(group.issues)}
            canEdit={canEdit}
            streams={activeStreams}
            expanded={expanded}
            runs={runs}
            runsState={runsState}
            busyIssue={busyIssue}
            onToggle={toggleExpanded}
            onRetryRuns={() => void loadRuns()}
            onMove={(issue, streamId) => void moveIssue(issue, streamId)}
            onEdit={(stream) => setEditing({ stream })}
            onArchive={setArchiving}
            onRestore={(stream) => void restore(stream)}
            onShowMoreDone={
              (filter === "all" || filter === "done") && doneLimit < BOARD_DONE_LIMIT_MAX ? () => setDoneLimit((n) => Math.min(BOARD_DONE_LIMIT_MAX, n + DONE_STEP)) : undefined
            }
          />
        ))
      )}

      <div className="flex justify-center">
        <Button
          size="sm"
          tone="quiet"
          testId="board-toggle-archived"
          expanded={includeArchived}
          onClick={() => setIncludeArchived((v) => !v)}
        >
          {t(includeArchived ? "projects.board_hide_archived" : "projects.board_show_archived")}
        </Button>
      </div>
      {includeArchived && !hasArchivedShown && (
        <p className="text-center text-[12px] text-ink-3" data-board-no-archived>
          {t("projects.board_no_archived")}
        </p>
      )}

      <DirectionDialog
        projectId={projectId}
        editing={editing}
        onClose={() => setEditing(null)}
        onSaved={() => {
          setEditing(null);
          void load();
        }}
      />
      <ArchiveDialog
        projectId={projectId}
        stream={archiving}
        onClose={() => setArchiving(null)}
        onArchived={() => {
          setArchiving(null);
          void load();
        }}
      />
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

function QuickAdd({ projectId, streams, onAdded }: { projectId: string; streams: ProjectStream[]; onAdded: () => void }) {
  const [title, setTitle] = useState("");
  const [streamId, setStreamId] = useState(UNFILED);
  const [busy, setBusy] = useState(false);
  const chosen = streams.some((s) => s.id === streamId) ? streamId : UNFILED;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const text = title.trim();
    if (!text || busy) return;
    setBusy(true);
    try {
      const issue = await createBoardIssue(projectId, text);
      if (chosen) await setIssueStream(projectId, issue.id, chosen);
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
      <select
        value={chosen}
        onChange={(e) => setStreamId(e.target.value)}
        aria-label={t("projects.board_quick_add_direction")}
        data-board-quick-add-direction
        className={cx(inputClass, "sm:w-52")}
      >
        <option value={UNFILED}>{t("projects.board_quick_add_auto")}</option>
        {streams.map((s) => (
          <option key={s.id} value={s.id}>
            {s.name}
          </option>
        ))}
      </select>
      <Button type="submit" tone="primary" icon="plus" busy={busy} disabled={!title.trim()} testId="board-quick-add-submit">
        {t("projects.board_quick_add_submit")}
      </Button>
    </form>
  );
}

function GroupCounts({ group }: { group: BoardGroup }) {
  return (
    <span className="flex flex-wrap items-center gap-x-2.5 gap-y-1" data-board-group-counts>
      {BOARD_LANES.map((lane) => {
        const count = group.counts[lane];
        if (count === 0) return null;
        return (
          <span
            key={lane}
            data-board-count={lane}
            className={cx("inline-flex items-center gap-1 text-[11.5px] tabular-nums", lane === "needs_user" ? "font-medium text-orange" : "text-ink-3")}
          >
            <span aria-hidden className={cx("size-1.5 rounded-full", laneDot[lane])} />
            {t("projects.board_count", { label: laneLabel(lane), count })}
          </span>
        );
      })}
    </span>
  );
}

function GroupSection({
  group,
  issues,
  canEdit,
  streams,
  expanded,
  runs,
  runsState,
  busyIssue,
  onToggle,
  onRetryRuns,
  onMove,
  onEdit,
  onArchive,
  onRestore,
  onShowMoreDone,
}: {
  group: BoardGroup;
  issues: BoardIssue[];
  canEdit: boolean;
  streams: ProjectStream[];
  expanded: ReadonlySet<string>;
  runs: Record<string, IssueRun[]> | null;
  runsState: "idle" | "loading" | "error";
  busyIssue: string | null;
  onToggle: (id: string) => void;
  onRetryRuns: () => void;
  onMove: (issue: BoardIssue, streamId: string) => void;
  onEdit: (stream: ProjectStream) => void;
  onArchive: (stream: ProjectStream) => void;
  onRestore: (stream: ProjectStream) => void;
  onShowMoreDone?: () => void;
}) {
  const stream = group.stream;
  const archived = stream?.status === "archived";
  const name = stream ? stream.name : t("projects.board_unfiled");
  const hidden = group.done_hidden ?? 0;
  return (
    <section
      aria-label={name}
      data-board-group={stream?.id ?? "unfiled"}
      className={cx("overflow-hidden rounded-card bg-surface shadow-card", archived && "opacity-75")}
    >
      <header className="flex flex-wrap items-start gap-2 border-b border-line px-4 py-3">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <Icon name={stream ? "target" : "inbox"} size={14} className="shrink-0 text-ink-3" />
            <h3 className="min-w-0 truncate text-[13.5px] font-semibold text-ink">{name}</h3>
            {archived && <Tag tone="neutral">{t("projects.board_archived_tag")}</Tag>}
          </div>
          <p className="mt-0.5 text-[12px] leading-snug text-ink-3">
            {stream ? stream.description : t("projects.board_unfiled_hint")}
          </p>
          <div className="mt-1.5">
            <GroupCounts group={group} />
          </div>
        </div>
        {canEdit && stream && (
          <div className="flex shrink-0 items-center gap-0.5">
            {archived ? (
              <Button size="sm" tone="quiet" icon="undo" onClick={() => onRestore(stream)} testId={`board-restore-${stream.id}`}>
                {t("projects.board_restore_direction")}
              </Button>
            ) : (
              <>
                <IconButton icon="pencil" label={t("projects.board_edit_direction_named", { name: stream.name })} onClick={() => onEdit(stream)} />
                <IconButton icon="archive" label={t("projects.board_archive_direction_named", { name: stream.name })} onClick={() => onArchive(stream)} />
              </>
            )}
          </div>
        )}
      </header>
      {issues.length === 0 ? (
        <p className="px-4 py-4 text-[12.5px] text-ink-3">{t("projects.board_group_empty")}</p>
      ) : (
        <ul className="divide-y divide-line">
          {issues.map((issue) => (
            <IssueCard
              key={issue.id}
              issue={issue}
              groupStreamId={stream?.id ?? UNFILED}
              canEdit={canEdit}
              streams={streams}
              open={expanded.has(issue.id)}
              runs={runs?.[issue.id]}
              runsState={runsState}
              busy={busyIssue === issue.id}
              onToggle={() => onToggle(issue.id)}
              onRetryRuns={onRetryRuns}
              onMove={(streamId) => onMove(issue, streamId)}
            />
          ))}
        </ul>
      )}
      {hidden > 0 && onShowMoreDone && (
        <div className="border-t border-line px-4 py-2">
          <Button size="sm" tone="quiet" onClick={onShowMoreDone} testId="board-show-more-done">
            {t("projects.board_show_more_done", { count: Math.min(hidden, DONE_STEP) })}
          </Button>
        </div>
      )}
    </section>
  );
}

function IssueCard({
  issue,
  groupStreamId,
  canEdit,
  streams,
  open,
  runs,
  runsState,
  busy,
  onToggle,
  onRetryRuns,
  onMove,
}: {
  issue: BoardIssue;
  /** The direction the card is drawn under; an Issue under an archived direction counts as unfiled for moving. */
  groupStreamId: string;
  canEdit: boolean;
  streams: ProjectStream[];
  open: boolean;
  runs: IssueRun[] | undefined;
  runsState: "idle" | "loading" | "error";
  busy: boolean;
  onToggle: () => void;
  onRetryRuns: () => void;
  onMove: (streamId: string) => void;
}) {
  const to = todoRoute(issue.id);
  const needsUser = issue.lane === "needs_user";
  const dormant = issue.agents.dormant_count ?? 0;
  const panelId = `board-sessions-${issue.id}`;
  const filed = issue.stream_id || groupStreamId;
  const current = streams.some((s) => s.id === filed) ? filed : UNFILED;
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
        {canEdit && (
          <select
            value={current}
            disabled={busy}
            onChange={(e) => onMove(e.target.value)}
            aria-label={t("projects.board_move_to_named", { title: issue.title })}
            data-board-move={issue.id}
            className="ml-auto h-7 max-w-[12rem] rounded-control bg-field px-2 text-[12px] text-ink-2 shadow-inset-field outline-none disabled:opacity-60"
          >
            <option value={UNFILED}>{t("projects.board_unfiled")}</option>
            {streams.map((s) => (
              <option key={s.id} value={s.id}>
                {s.name}
              </option>
            ))}
          </select>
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

function DirectionDialog({
  projectId,
  editing,
  onClose,
  onSaved,
}: {
  projectId: string;
  editing: { stream: ProjectStream | null } | null;
  onClose: () => void;
  onSaved: () => void;
}) {
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [busy, setBusy] = useState(false);
  const stream = editing?.stream ?? null;

  useEffect(() => {
    if (!editing) return;
    setName(editing.stream?.name ?? "");
    setDescription(editing.stream?.description ?? "");
  }, [editing]);

  const save = async () => {
    const trimmed = name.trim();
    if (!trimmed || busy) return;
    setBusy(true);
    try {
      if (stream) await updateProjectStream(projectId, stream.id, { name: trimmed, description: description.trim() });
      else await createProjectStream(projectId, { name: trimmed, description: description.trim() || undefined });
      onSaved();
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={editing !== null}
      onClose={() => !busy && onClose()}
      title={t(stream ? "projects.board_edit_direction" : "projects.board_new_direction")}
      width={420}
      footer={
        <>
          <Button tone="quiet" onClick={onClose} disabled={busy}>
            {t("common.cancel")}
          </Button>
          <Button tone="primary" busy={busy} disabled={!name.trim()} onClick={() => void save()} testId="board-direction-save">
            {t(stream ? "projects.board_direction_save" : "projects.board_direction_create")}
          </Button>
        </>
      }
    >
      <form
        className="space-y-3"
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
      >
        <Field label={t("projects.board_direction_name")}>
          <input
            type="text"
            value={name}
            onChange={(e) => setName(e.target.value)}
            className={inputClass}
            maxLength={80}
            data-board-direction-field="name"
          />
        </Field>
        <Field label={t("projects.board_direction_description")}>
          <textarea
            value={description}
            onChange={(e) => setDescription(e.target.value)}
            className={textareaClass}
            rows={3}
            data-board-direction-field="description"
          />
        </Field>
      </form>
    </Dialog>
  );
}

function ArchiveDialog({
  projectId,
  stream,
  onClose,
  onArchived,
}: {
  projectId: string;
  stream: ProjectStream | null;
  onClose: () => void;
  onArchived: () => void;
}) {
  const [busy, setBusy] = useState(false);
  const archive = async () => {
    if (!stream) return;
    setBusy(true);
    try {
      await archiveProjectStream(projectId, stream.id);
      onArchived();
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog
      open={stream !== null}
      onClose={() => !busy && onClose()}
      title={t("projects.board_archive_confirm_title", { name: stream?.name ?? "" })}
      width={420}
      footer={
        <>
          <Button tone="quiet" onClick={onClose} disabled={busy}>
            {t("common.cancel")}
          </Button>
          <Button tone="primary" busy={busy} onClick={() => void archive()} testId="board-archive-confirm">
            {t("projects.board_archive_button")}
          </Button>
        </>
      }
    >
      <p className="text-[13px] leading-relaxed text-ink-2">{t("projects.board_archive_confirm_body")}</p>
    </Dialog>
  );
}
