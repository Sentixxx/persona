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
  type ProjectTodoSession,
} from "../../lib/projects";
import { href, onLinkClick } from "../../lib/router";
import { useStore } from "../../lib/store";
import { stateName } from "../../lib/state-labels";
import type { Machine, Session } from "../../lib/types";
import type { Todo } from "../../lib/todos";
import { Button, cx, Menu, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { Pill } from "../settings/SettingsParts";

export interface ResolvedSubject {
  title: string;
  subtitle?: string;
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
      if (row) {
        return {
          title: sessionTitle(row),
          subtitle: host || undefined,
        };
      }
      return {
        title: assignment.title || t("projects.fallback_session"),
        subtitle: host || undefined,
      };
    }
    case "todo": {
      const td = ctx.todos.find((x) => x.id === assignment.subject_id && sameManager(x.manager, ctx.manager));
      if (td) {
        return {
          title: td.title || assignment.title || t("projects.fallback_todo"),
          subtitle: td.due_date || undefined,
        };
      }
      return { title: assignment.title || t("projects.fallback_todo") };
    }
    case "inbox_item": {
      const item = ctx.inboxItems.find((x) => x.id === assignment.subject_id && sameManager(x.manager, ctx.manager));
      if (item) {
        return {
          title: item.title || t("projects.fallback_inbox"),
          subtitle: [item.where || item.sender, item.account_name].filter(Boolean).join(" · ") || undefined,
        };
      }
      return { title: t("projects.fallback_inbox") };
    }
  }
}

export interface BindableProjectSession {
  machine_id: string;
  session_id: string;
  title: string;
}

export function MemberRow({
  assignment,
  projects,
  currentProjectId,
  busy = false,
  onMove,
  onSuggestion,
  onDispatchTodo,
  onBindSession,
  bindableSessions,
  resolvedOverride,
}: {
  assignment: ProjectAssignment;
  /** All known projects (only active ones other than currentProjectId are offered as move targets). */
  projects: readonly ProjectRecord[];
  /** Present when shown inside a specific Project page; omitted in Unsorted. */
  currentProjectId?: string;
  busy?: boolean;
  onMove: (assignment: ProjectAssignment, targetProjectId: string) => void;
  onSuggestion?: (assignment: ProjectAssignment, action: "confirm" | "dismiss") => void;
  onDispatchTodo?: (assignment: ProjectAssignment, title: string) => void;
  onBindSession?: (assignment: ProjectAssignment, session: BindableProjectSession, title: string) => void;
  bindableSessions?: readonly BindableProjectSession[];
  /** Optional display override for deterministic tests or showcases. */
  resolvedOverride?: ResolvedSubject;
}) {
  const sessionsByMachine = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const machines = useStore((s) => s.machines);
  const todos = useStore((s) => s.todos);
  const conversations = useStore((s) => s.assistant?.conversations);
  const inboxItems = useInbox((s) => s.items);
  const manager = useShownManager();
  const moveMenu = useMenu();
  const bindMenu = useMenu();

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

  const todoItem =
    assignment.subject_kind === "todo"
      ? todos.find((x) => x.id === assignment.subject_id && sameManager(x.manager, manager))
      : undefined;
  const todoDone = Boolean(assignment.todo_done || (todoItem?.done_at && !todoItem?.start_error));
  const todoSessions: ProjectTodoSession[] =
    assignment.subject_kind === "todo" ? (assignment.sessions ?? []) : [];
  const bindMenuItems: MenuItem[] =
    (bindableSessions ?? []).length > 0
      ? (bindableSessions ?? []).map((sess) => ({
          key: `bind:${sess.machine_id}:${sess.session_id}`,
          label: sess.title || sess.session_id,
          icon: "agent" as const,
          onSelect: () => {
            onBindSession?.(assignment, sess, resolved.title);
          },
        }))
      : [
          {
            key: "-empty-bind",
            label: t("projects.bind_session_empty"),
            disabled: true,
            onSelect: () => {},
          },
        ];

  const metaParts: string[] = [];
  if (resolved.subtitle) metaParts.push(resolved.subtitle);
  if (assignment.source) metaParts.push(filingSourceLabel(assignment.source));
  if (assignment.updated_at) metaParts.push(ago(assignment.updated_at));

  return (
    <div
      data-member-row={`${assignment.subject_kind}:${assignment.subject_id}`}
      className={cx("flex items-start gap-3 px-4 py-3 transition-colors hover:bg-hover/60 sm:items-center", assignment.subject_kind === "todo" && (onDispatchTodo || onBindSession) && "grid grid-cols-[auto_minmax(0,1fr)] sm:flex")}
    >
      <span className="mt-0.5 flex size-8 shrink-0 items-center justify-center rounded-[9px] bg-field text-ink-2 sm:mt-0">
        <Icon name={KIND_ICON[assignment.subject_kind]} size={15} />
      </span>

      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-1.5">
          {to ? (
            <a
              href={href(to)}
              onClick={(e) => onLinkClick(e, to)}
              className="touch-hit min-w-0 truncate text-[13.5px] font-medium text-ink hover:text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
            >
              {resolved.title}
            </a>
          ) : (
            <span className="min-w-0 truncate text-[13.5px] font-medium text-ink">{resolved.title}</span>
          )}

          {assignment.locked && (
            <span
              className="inline-flex items-center gap-1 rounded-full bg-field px-1.5 py-0.5 text-[11px] font-medium text-ink-2"
              title={t("projects.locked_hint")}
            >
              <Icon name="lock" size={11} />
              {t("projects.locked_label")}
            </span>
          )}

          {assignment.state === "suggested" && (
            <Pill tone="accent">
              {suggestedProject
                ? t("projects.suggested_for", { name: suggestedProject.name })
                : t("projects.state_suggested")}
            </Pill>
          )}

          {assignment.state === "unassigned" && (
            <Pill>{t("projects.state_unassigned")}</Pill>
          )}

          {assignment.subject_kind === "todo" && todoDone && (
            <Pill tone="green">{t("projects.todo_done_badge")}</Pill>
          )}
        </div>

        <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-[12px] text-ink-3">
          {metaParts.length > 0 && <span className="truncate">{metaParts.join(" · ")}</span>}
        </div>

        {todoSessions.length > 0 && (
          <div className="mt-1.5 flex flex-wrap items-center gap-1.5">
            {todoSessions.map((sess) => {
              const sessRoute = {
                name: "session" as const,
                mid: sess.machine_id,
                sid: sess.session_id,
              };
              const status = sess.live_state;
              const statusLabel = status === "working" || status === "idle" || status === "needs_you" || status === "offline" || status === "error" ? stateName(status) : "";
              const running = status === "working" || status === "needs_you";
              return (
                <a
                  key={`${sess.machine_id}/${sess.session_id}`}
                  href={href(sessRoute)}
                  onClick={(e) => onLinkClick(e, sessRoute)}
                  className="touch-hit inline-flex h-6 max-w-60 items-center gap-1.5 rounded-full bg-field px-2 text-submeta font-medium text-ink-2 transition-colors hover:bg-hover-2 hover:text-ink"
                >
                  <span
                    className={cx(
                      "size-1.5 shrink-0 rounded-full",
                      running ? "bg-green" : status === "error" ? "bg-red" : "bg-ink-3",
                    )}
                  />
                  <span className="truncate">{sess.title || t("projects.fallback_session")}</span>
                  {statusLabel && <span className="shrink-0 text-submeta text-ink-3">{statusLabel}</span>}
                </a>
              );
            })}
          </div>
        )}

        {assignment.reason && (
          <p className="mt-1 line-clamp-2 text-[12px] leading-relaxed text-ink-2">{assignment.reason}</p>
        )}

        {activeCandidates.length > 0 && (
          <div className="mt-1.5 flex flex-wrap items-center gap-1.5">
            <span className="text-[11.5px] text-ink-3">{t("projects.candidates_label")}</span>
            {activeCandidates.map((cand) => (
              <button
                key={cand.id}
                type="button"
                disabled={busy}
                onClick={() => onMove(assignment, cand.id)}
                className="touch-hit inline-flex h-6 items-center gap-1 whitespace-nowrap rounded-full bg-field px-2 text-[11.5px] font-medium text-ink-2 transition-colors hover:bg-hover-2 hover:text-ink disabled:opacity-50"
              >
                <Icon name="folder" size={11} />
                {cand.name}
              </button>
            ))}
          </div>
        )}
      </div>

      <div className={cx("flex shrink-0 items-center gap-1.5", assignment.subject_kind === "todo" && (onDispatchTodo || onBindSession) && "col-start-2 flex-wrap sm:flex-nowrap")}>
        {assignment.subject_kind === "todo" && !todoDone && onDispatchTodo && (
          <Button
            size="sm"
            tone="secondary"
            disabled={busy}
            className="whitespace-nowrap"
            onClick={() => onDispatchTodo(assignment, resolved.title)}
          >
            {t("projects.dispatch_todo")}
          </Button>
        )}
        {canAcceptSuggestion && suggestedProject && (
          <Button
            size="sm"
            tone="secondary"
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
          onClick={moveMenu.open}
          className={cx(
            "touch-hit inline-flex h-8 items-center gap-1 whitespace-nowrap rounded-control px-2.5 text-tree-row font-medium text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink disabled:opacity-50",
            moveMenu.anchor && "bg-hover text-ink",
          )}
        >
          <span>{t("projects.move_to")}</span>
          <Icon name="chevron" size={12} className="text-ink-3" />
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
        {assignment.subject_kind === "todo" && onBindSession && (
          <>
            <button
              type="button"
              disabled={busy}
              aria-haspopup="menu"
              aria-expanded={Boolean(bindMenu.anchor)}
              onClick={bindMenu.open}
              className={cx(
                "touch-hit inline-flex h-8 items-center gap-1 whitespace-nowrap rounded-control px-2.5 text-tree-row font-medium text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink disabled:opacity-50",
                bindMenu.anchor && "bg-hover text-ink",
              )}
            >
              <span>{t("projects.bind_session")}</span>
              <Icon name="chevron" size={12} className="text-ink-3" />
            </button>
            {bindMenu.anchor && (
              <Menu
                anchor={bindMenu.anchor}
                onClose={bindMenu.close}
                align="right"
                width={240}
                header={t("projects.bind_session_header")}
                items={bindMenuItems}
              />
            )}
          </>
        )}
      </div>
    </div>
  );
}
