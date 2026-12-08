// A filed member row (session, to-do, or Inbox item) inside a Project page or Unsorted view.
// Resolves human-readable titles from client state when loaded, links to the existing view,
// and offers a "Move to…" menu calling PUT /api/v1/projects/assignments (owner filing, locked).
import { t } from "../../i18n";
import { ago, sessionTitle } from "../../lib/format";
import { useInbox, type InboxItem } from "../../lib/inbox";
import { sameManager, useShownManager } from "../../lib/manager-choice";
import { machineWithHub } from "../../lib/mesh";
import {
  parseSessionSubjectId,
  subjectRoute,
  type ProjectAssignment,
  type ProjectRecord,
  type ProjectSubjectKind,
} from "../../lib/projects";
import { href, onLinkClick } from "../../lib/router";
import type { SessionTreeView } from "../../lib/session-tree-wire";
import { useStore } from "../../lib/store";
import type { Machine, Session } from "../../lib/types";
import type { Todo } from "../../lib/todos";
import { Button, cx, Menu, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { attentionTone, Chip, chipClass, statusDotClass } from "../session-tree/SessionWorkspaceView";

export interface ResolvedSubject {
  title: string;
  subtitle?: string;
}

export type ProjectSessionStatus = "working" | "needs_you" | "in_review" | "unread" | "error" | "idle" | "history";

export function resolveSessionStatus(row?: Session, treeView?: SessionTreeView): ProjectSessionStatus {
  const proj = treeView?.projection;
  const nodeState = treeView?.node.state;
  if (proj) {
    if (
      proj.bucket === "history" ||
      proj.status === "offline" ||
      proj.live === false ||
      nodeState === "completed" ||
      nodeState === "canceled" ||
      nodeState === "archived"
    ) {
      return "history";
    }
    if (proj.needs_you || proj.status === "needs_you" || nodeState === "needs_you") return "needs_you";
    if (proj.has_error || proj.status === "error" || nodeState === "error" || nodeState === "failed") return "error";
    if (nodeState === "in_review") return "in_review";
    if (proj.status === "working") return "working";
    if (proj.unread || proj.status === "unread") return "unread";
    return "idle";
  }
  if (row) {
    if (row.archived || row.status === "offline") return "history";
    if (row.status === "working") return "working";
    if (row.status === "waiting" || row.status === "error") return row.status === "error" ? "error" : "needs_you";
    return "idle";
  }
  return "history";
}

export function isSessionActiveStatus(status: ProjectSessionStatus): boolean {
  return status !== "history";
}

function basePathLabel(raw?: string): string {
  if (!raw) return "";
  const clean = raw.replaceAll("\\", "/").replace(/\/+$/, "");
  if (!clean) return "";
  const parts = clean.split("/");
  return parts[parts.length - 1] || "";
}

function shortSessionFallback(sid: string): string {
  const trimmed = sid.trim();
  if (!trimmed) return t("projects.fallback_session");
  const short = trimmed.length > 10 ? trimmed.slice(0, 8) : trimmed;
  return `${t("projects.fallback_session")} ${short}`;
}

function statusText(status: ProjectSessionStatus): string {
  return t(`projects.sessions_status_${status}`);
}

const KIND_ICON: Record<ProjectSubjectKind, IconName> = {
  session: "agent",
  todo: "todo",
  inbox_item: "inbox",
};

const SOURCE_LABEL_KEY: Record<string, string> = {
  user: "projects.source_user",
  todo_link: "projects.source_todo_link",
  parent_inherit: "projects.source_parent_inherit",
  explicit_binding: "projects.source_explicit_binding",
  rule: "projects.source_rule",
  model: "projects.source_model",
  import: "projects.source_import",
};

export function filingSourceLabel(source: string): string {
  const key = SOURCE_LABEL_KEY[source];
  return key ? t(key) : source;
}

export function resolveSubjectDisplay(
  assignment: Pick<ProjectAssignment, "subject_kind" | "subject_id" | "title">,
  ctx: {
    sessionsByMachine: Record<string, Session[]>;
    sessionSummaries: readonly Session[];
    machines: readonly Machine[];
    todos: readonly Todo[];
    inboxItems: readonly InboxItem[];
    conversations?: readonly Session[];
    manager?: string;
    treeView?: SessionTreeView;
  },
): ResolvedSubject {
  switch (assignment.subject_kind) {
    case "session": {
      const ref = parseSessionSubjectId(assignment.subject_id);
      if (!ref) return { title: assignment.title || t("projects.fallback_session") };
      const row =
        (ctx.sessionsByMachine[ref.mid] ?? []).find((s) => s.session_id === ref.sid) ??
        ctx.sessionSummaries.find((s) => s.machine_id === ref.mid && s.session_id === ref.sid) ??
        (ctx.conversations ?? []).find(
          (s) => s.machine_id === ref.mid && s.session_id === ref.sid && sameManager(s.manager, ctx.manager),
        );
      const host = machineWithHub(ref.mid, ctx.machines as Machine[]);
      const proj = ctx.treeView?.projection;
      const node = ctx.treeView?.node;
      const folder = proj?.place_label || basePathLabel(proj?.full_path) || basePathLabel(node?.workspace.path) || basePathLabel(row?.cwd);
      const branch = proj?.branch || node?.workspace.branch || "";
      const agent = proj?.agent || row?.agent || "";
      const subtitleParts = [folder, branch, agent, host].filter(Boolean);
      const subtitle = subtitleParts.length > 0 ? subtitleParts.join(" · ") : undefined;
      if (row) {
        return {
          title: sessionTitle(row),
          subtitle,
        };
      }
      const treeTitle = proj?.title?.trim() || node?.title?.trim() || "";
      if (treeTitle) {
        return {
          title: treeTitle,
          subtitle,
        };
      }
      return {
        title: assignment.title?.trim() || folder || shortSessionFallback(ref.sid),
        subtitle,
      };
    }
    case "todo": {
      const td = ctx.todos.find((x) => x.id === assignment.subject_id && sameManager(x.manager, ctx.manager));
      if (td) {
        return {
          title: td.title || t("projects.fallback_todo"),
          subtitle: td.due_date || undefined,
        };
      }
      return { title: assignment.title?.trim() || t("projects.fallback_todo") };
    }
    case "inbox_item": {
      const item = ctx.inboxItems.find((x) => x.id === assignment.subject_id && sameManager(x.manager, ctx.manager));
      if (item) {
        return {
          title: item.title || t("projects.fallback_inbox"),
          subtitle: [item.where || item.sender, item.account_name].filter(Boolean).join(" · ") || undefined,
        };
      }
      return { title: assignment.title?.trim() || t("projects.fallback_inbox") };
    }
  }
}

export function MemberRow({
  assignment,
  projects,
  currentProjectId,
  busy = false,
  onMove,
  onSuggestion,
  resolvedOverride,
  treeView,
}: {
  assignment: ProjectAssignment;
  /** All known projects (only active ones other than currentProjectId are offered as move targets). */
  projects: readonly ProjectRecord[];
  /** Present when shown inside a specific Project page; omitted in Unsorted. */
  currentProjectId?: string;
  busy?: boolean;
  onMove: (assignment: ProjectAssignment, targetProjectId: string) => void;
  onSuggestion?: (assignment: ProjectAssignment, action: "confirm" | "dismiss") => void;
  /** Optional display override for deterministic tests or showcases. */
  resolvedOverride?: ResolvedSubject;
  /** Optional matched SessionTreeView when rendering a session member. */
  treeView?: SessionTreeView;
}) {
  const sessionsByMachine = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const machines = useStore((s) => s.machines);
  const todos = useStore((s) => s.todos);
  const conversations = useStore((s) => s.assistant?.conversations);
  const inboxItems = useInbox((s) => s.items);
  const manager = useShownManager();
  const moveMenu = useMenu();

  const sessionRef = assignment.subject_kind === "session" ? parseSessionSubjectId(assignment.subject_id) : null;
  const liveSession = sessionRef
    ? ((sessionsByMachine[sessionRef.mid] ?? []).find((s) => s.session_id === sessionRef.sid) ??
      sessionSummaries.find((s) => s.machine_id === sessionRef.mid && s.session_id === sessionRef.sid) ??
      (conversations ?? []).find(
        (s) => s.machine_id === sessionRef.mid && s.session_id === sessionRef.sid && sameManager(s.manager, manager),
      ))
    : undefined;
  const sessionStatus = assignment.subject_kind === "session" ? resolveSessionStatus(liveSession, treeView) : null;
  const linkedTodoId = treeView?.node.todo_id || liveSession?.todo?.id || "";
  const linkedTodo = linkedTodoId ? todos.find((td) => td.id === linkedTodoId) : undefined;
  const linkedTodoTitle = linkedTodo?.title || liveSession?.todo?.title || "";
  const dirtyWorktree = Boolean(treeView?.node.workspace.dirty || (treeView?.rollup.dirty_worktrees ?? 0) > 0);
  const childCount = treeView ? Math.max(0, (treeView.rollup.total ?? 1) - 1) : 0;

  const resolved =
    resolvedOverride ??
    resolveSubjectDisplay(assignment, {
      sessionsByMachine,
      sessionSummaries,
      machines,
      todos,
      inboxItems,
      conversations,
      manager,
      treeView,
    });
  const to = subjectRoute(assignment.subject_kind, assignment.subject_id, manager);

  const projectById = new Map(projects.map((p) => [p.id, p]));
  const targets = projects.filter((p) => p.status === "active" && p.id !== currentProjectId);
  const suggestedProject = assignment.state === "suggested" && assignment.project_id ? projectById.get(assignment.project_id) : undefined;
  const canAcceptSuggestion = Boolean(suggestedProject && suggestedProject.status === "active");
  const activeCandidates = (assignment.candidates ?? [])
    .map((cid) => projectById.get(cid))
    .filter((p): p is ProjectRecord => Boolean(p && p.status === "active" && p.id !== currentProjectId));

  const menuItems: MenuItem[] = [
    ...targets.map(
      (p): MenuItem => ({
        key: `project:${p.id}`,
        label: p.name,
        icon: "folder",
        onSelect: () => {
          onMove(assignment, p.id);
        },
      }),
    ),
    ...(targets.length === 0
      ? [
          {
            key: "-none",
            label: t("projects.move_no_targets"),
            disabled: true,
            onSelect: () => {},
          },
        ]
      : []),
    ...(assignment.suggestion_actions && onSuggestion
      ? [{
          key: "dismiss-suggestion",
          label: t("projects.dismiss_suggestion"),
          onSelect: () => onSuggestion(assignment, "dismiss"),
        }]
      : []),
    {
      key: "hold-out",
      label: t("projects.move_no_project"),
      icon: "minus",
      divider: true,
      onSelect: () => {
        onMove(assignment, "");
      },
    },
  ];

  const metaParts: string[] = [];
  if (resolved.subtitle) metaParts.push(resolved.subtitle);
  const displaySource =
    assignment.source === "model" && assignment.state === "assigned"
      ? filingSourceLabel("rule")
      : assignment.source
        ? filingSourceLabel(assignment.source)
        : "";
  const activityAt = treeView?.projection?.sort_at || assignment.updated_at;
  if (activityAt) metaParts.push(ago(activityAt));
  const showReasonBody = Boolean(assignment.reason && assignment.state !== "assigned");

  const attention = sessionStatus ? attentionTone(sessionStatus) : null;
  const hasMetaChips = Boolean(
    dirtyWorktree || linkedTodoId || childCount > 0 || assignment.locked || displaySource || assignment.state === "unassigned",
  );

  return (
    <div
      data-member-row={`${assignment.subject_kind}:${assignment.subject_id}`}
      className="group flex items-start gap-3 px-4 py-3 transition-colors hover:bg-hover/50 focus-within:bg-hover/40"
    >
      <span
        className="relative mt-px flex size-7 shrink-0 items-center justify-center rounded-[8px] bg-surface text-ink-2 shadow-btn"
        title={sessionStatus ? statusText(sessionStatus) : undefined}
      >
        <Icon name={KIND_ICON[assignment.subject_kind]} size={14} />
        {sessionStatus && (
          <span
            aria-label={statusText(sessionStatus)}
            className={cx(
              "absolute -right-[3px] -bottom-[3px] size-2.5 rounded-full ring-2 ring-surface",
              statusDotClass(sessionStatus),
            )}
          />
        )}
      </span>

      <div className="min-w-0 flex-1">
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
          {to ? (
            <a
              href={href(to)}
              onClick={(e) => onLinkClick(e, to)}
              title={resolved.title}
              className="touch-hit min-w-0 max-w-full truncate rounded-[3px] text-[13px] font-medium tracking-[-0.005em] text-ink decoration-ink-3/50 underline-offset-[3px] transition-colors hover:text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
            >
              {resolved.title}
            </a>
          ) : (
            <span title={resolved.title} className="min-w-0 max-w-full truncate text-[13px] font-medium tracking-[-0.005em] text-ink">
              {resolved.title}
            </span>
          )}

          {sessionStatus && attention && <Chip tone={attention}>{statusText(sessionStatus)}</Chip>}

          {assignment.state === "suggested" && (
            <Chip tone="accent">
              <Icon name="sparkles" size={10} />
              {suggestedProject
                ? t("projects.suggested_for", { name: suggestedProject.name })
                : t("projects.state_suggested")}
            </Chip>
          )}
        </div>

        <div className="mt-1 flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 text-[11.5px] text-ink-3">
          {metaParts.length > 0 && <span className="min-w-0 max-w-full truncate">{metaParts.join(" · ")}</span>}
          {hasMetaChips && (
            <span className="ml-0.5 inline-flex min-w-0 flex-wrap items-center gap-1">
              {dirtyWorktree && <Chip tone="orange">{t("projects.sessions_dirty_worktree")}</Chip>}
              {linkedTodoId && (
                <a
                  href={href({ name: "todos", id: linkedTodoId })}
                  onClick={(e) => onLinkClick(e, { name: "todos", id: linkedTodoId })}
                  title={linkedTodoTitle || linkedTodoId}
                  className={cx(chipClass("neutral"), "max-w-[200px] transition-colors hover:bg-hover hover:text-ink")}
                >
                  <Icon name="todo" size={10} className="shrink-0" />
                  <span className="truncate">{linkedTodoTitle || t("projects.sessions_todo_linked")}</span>
                </a>
              )}
              {childCount > 0 && (
                <Chip tone="muted" className="tabular-nums">
                  <Icon name="branch" size={10} />
                  {t("projects.sessions_children_count", { count: childCount })}
                </Chip>
              )}
              {assignment.locked && (
                <Chip tone="muted" title={t("projects.locked_hint")}>
                  <Icon name="lock" size={10} />
                  {t("projects.locked_label")}
                </Chip>
              )}
              {assignment.state === "unassigned" && <Chip tone="muted">{t("projects.state_unassigned")}</Chip>}
              {displaySource && (
                <Chip tone="muted" title={assignment.reason || undefined}>
                  {displaySource}
                </Chip>
              )}
            </span>
          )}
        </div>

        {showReasonBody && (
          <p className="mt-2 line-clamp-2 border-l-2 border-accent/30 pl-2.5 text-[12px] leading-relaxed break-words text-ink-2 [overflow-wrap:anywhere]">
            {assignment.reason}
          </p>
        )}

        {activeCandidates.length > 0 && (
          <div className="mt-2 flex flex-wrap items-center gap-1">
            <span className="mr-0.5 text-[11.5px] text-ink-3">{t("projects.candidates_label")}</span>
            {activeCandidates.map((cand) => (
              <button
                key={cand.id}
                type="button"
                disabled={busy}
                onClick={() => onMove(assignment, cand.id)}
                className={cx(
                  chipClass("neutral"),
                  "touch-hit h-6 rounded-[6px] px-2 text-[11.5px] transition-colors hover:bg-hover hover:text-ink disabled:opacity-50",
                )}
              >
                <Icon name="folder" size={11} />
                {cand.name}
              </button>
            ))}
          </div>
        )}
      </div>

      <div className="flex shrink-0 items-center gap-1">
        {canAcceptSuggestion && suggestedProject && (
          <Button
            size="sm"
            tone="secondary"
            icon="check"
            disabled={busy}
            className="whitespace-nowrap"
            onClick={() => {
              if (assignment.suggestion_actions && onSuggestion) onSuggestion(assignment, "confirm");
              else onMove(assignment, suggestedProject.id);
            }}
          >
            {t("projects.accept_suggestion")}
          </Button>
        )}
        <button
          type="button"
          disabled={busy}
          aria-haspopup="menu"
          aria-expanded={Boolean(moveMenu.anchor)}
          aria-label={t("projects.move_to_aria", { title: resolved.title })}
          title={t("projects.move_to")}
          onClick={moveMenu.open}
          className={cx(
            "touch-hit inline-flex size-7 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-accent disabled:opacity-50",
            moveMenu.anchor && "bg-hover text-ink",
          )}
        >
          <Icon name="more" size={14} />
        </button>
        {moveMenu.anchor && (
          <Menu
            anchor={moveMenu.anchor}
            onClose={moveMenu.close}
            align="right"
            width={220}
            header={t("projects.move_menu_header")}
            items={menuItems}
          />
        )}
      </div>
    </div>
  );
}
