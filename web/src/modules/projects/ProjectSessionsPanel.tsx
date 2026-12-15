// Project Sessions adapter over the unified SessionWorkspaceView:
// fuses project member assignments with hierarchical SessionTree nodes,
// isolates pending model suggestions into a top Triage strip, and supports
// inline state transitions, sub-session spawning, and compact move actions.
import { useMemo, useState } from "react";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { sameManager, useShownManager } from "../../lib/manager-choice";
import {
  parseSessionSubjectId,
  subjectRoute,
  type ProjectAssignment,
  type ProjectRecord,
} from "../../lib/projects";
import type {
  SessionTreeNode,
  SessionTreeState,
  SessionTreeView,
  WorkspaceMode,
} from "../../lib/session-tree-wire";
import { useStore } from "../../lib/store";
import type { Machine, Session } from "../../lib/types";
import { cx, Menu, toast, useMenu, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import {
  chipClass,
  QuickSpawnSessionDialog,
  SessionWorkspaceView,
  type UnifiedSessionItem,
  type WorkspaceViewMode,
} from "../session-tree/SessionWorkspaceView";
import {
  filingSourceLabel,
  isSessionActiveStatus,
  MemberRow,
  resolveSessionStatus,
  resolveSubjectDisplay,
  type ResolvedSubject,
} from "./MemberRow";

function treeLookupKey(mid: string, sid: string): string {
  return `${mid}\0${sid}`;
}

function indexTreeViews(views: readonly SessionTreeView[]): Map<string, SessionTreeView> {
  const map = new Map<string, SessionTreeView>();
  const walk = (list?: readonly SessionTreeView[]) => {
    if (!list) return;
    for (const v of list) {
      if (v.node.machine_id && v.node.session_id) {
        map.set(treeLookupKey(v.node.machine_id, v.node.session_id), v);
      }
      if (v.node.resume_handle && v.node.machine_id) {
        map.set(treeLookupKey(v.node.machine_id, v.node.resume_handle), v);
      }
      walk(v.children);
    }
  };
  walk(views);
  return map;
}

function findProjectRootTree(views: readonly SessionTreeView[], projectId: string): SessionTreeView | undefined {
  for (const v of views) {
    if (v.node.kind === "project" && v.projection?.project_id === projectId) return v;
  }
  return undefined;
}

function CompactMoveMenu({
  assignment,
  title,
  projects,
  currentProjectId,
  busy,
  stageItems,
  onMove,
}: {
  assignment: ProjectAssignment;
  title: string;
  projects: readonly ProjectRecord[];
  currentProjectId: string;
  busy: boolean;
  /** Board columns this session can move to, offered first as a submenu (the keyboard and touch path for drag). */
  stageItems?: MenuItem[];
  onMove: (assignment: ProjectAssignment, targetProjectId: string) => void;
}) {
  const moveMenu = useMenu();
  const targets = projects.filter((p) => p.status === "active" && p.id !== currentProjectId);
  const hasStages = Boolean(stageItems?.length);
  const menuItems: MenuItem[] = [
    ...(hasStages
      ? [
          {
            key: "stage",
            label: t("projects.sessions_move_stage"),
            icon: "arrowRight" as const,
            children: stageItems,
            onSelect: () => {},
          },
        ]
      : []),
    ...targets.map(
      (p, i): MenuItem => ({
        key: `project:${p.id}`,
        label: p.name,
        icon: "folder",
        divider: hasStages && i === 0,
        onSelect: () => onMove(assignment, p.id),
      }),
    ),
    ...(targets.length === 0
      ? [{ key: "-none", label: t("projects.move_no_targets"), disabled: true, divider: hasStages, onSelect: () => {} }]
      : []),
    {
      key: "hold-out",
      label: t("projects.move_no_project"),
      icon: "minus",
      divider: true,
      onSelect: () => onMove(assignment, ""),
    },
  ];

  return (
    <>
      <button
        type="button"
        disabled={busy}
        aria-haspopup="menu"
        aria-expanded={Boolean(moveMenu.anchor)}
        aria-label={t("projects.move_to_aria", { title })}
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
    </>
  );
}

export function ProjectSessionsPanel({
  project,
  projects,
  assignments,
  treeViews,
  hasMore,
  loadingMore,
  movingKey,
  resolvedMap,
  onMove,
  onSuggestion,
  onLoadMore,
  onRefresh,
  dormantCount,
  dormantLoaded,
  dormantLoading,
  onLoadDormant,
  viewMode,
  onViewModeChange,
}: {
  project: ProjectRecord;
  projects: readonly ProjectRecord[];
  assignments: readonly ProjectAssignment[];
  treeViews: readonly SessionTreeView[];
  hasMore: boolean;
  loadingMore: boolean;
  movingKey: string | null;
  resolvedMap?: Record<string, ResolvedSubject>;
  onMove: (assignment: ProjectAssignment, targetProjectId: string) => void;
  onSuggestion?: (assignment: ProjectAssignment, action: "confirm" | "dismiss") => void;
  onLoadMore: () => void;
  onRefresh?: () => void;
  dormantCount?: number;
  dormantLoaded?: boolean;
  dormantLoading?: boolean;
  onLoadDormant?: () => void;
  viewMode?: WorkspaceViewMode;
  onViewModeChange?: (mode: WorkspaceViewMode) => void;
}) {
  const [triageOpen, setTriageOpen] = useState(true);
  const [spawnTarget, setSpawnTarget] = useState<{ node: SessionTreeNode; title: string; path?: string } | null>(null);
  const [spawning, setSpawning] = useState(false);

  const sessionsByMachine = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const machines = useStore((s) => s.machines);
  const todos = useStore((s) => s.todos);
  const conversations = useStore((s) => s.assistant?.conversations);
  const manager = useShownManager();

  const treeByKey = useMemo(() => indexTreeViews(treeViews), [treeViews]);
  const projectRoot = useMemo(() => findProjectRootTree(treeViews, project.id), [treeViews, project.id]);

  const { suggestedRows, unifiedItems } = useMemo(() => {
    const suggested: ProjectAssignment[] = [];
    const assignmentByPair = new Map<string, ProjectAssignment>();

    for (const a of assignments) {
      if (a.state === "suggested") {
        suggested.push(a);
        continue;
      }
      const ref = parseSessionSubjectId(a.subject_id);
      if (ref) assignmentByPair.set(treeLookupKey(ref.mid, ref.sid), a);
    }

    const seenPairs = new Set<string>();

    const buildFromAssignmentOrTree = (
      mid: string,
      sid: string,
      assignment?: ProjectAssignment,
      treeView?: SessionTreeView,
    ): UnifiedSessionItem => {
      const pairKey = treeLookupKey(mid, sid);
      seenPairs.add(pairKey);

      const syntheticAssignment: ProjectAssignment = assignment ?? {
        subject_kind: "session",
        subject_id: JSON.stringify([mid, sid]),
        project_id: project.id,
        state: "assigned",
        source: "parent_inherit",
        locked: false,
        confidence: 1,
        title: treeView?.projection?.title || treeView?.node.title || "",
        updated_at: treeView?.projection?.sort_at || treeView?.node.updated_at || "",
      };

      const rowKey = `${syntheticAssignment.subject_kind}:${syntheticAssignment.subject_id}`;
      const liveSession: Session | undefined =
        (sessionsByMachine[mid] ?? []).find((s) => s.session_id === sid) ??
        sessionSummaries.find((s) => s.machine_id === mid && s.session_id === sid) ??
        (conversations ?? []).find(
          (s) => s.machine_id === mid && s.session_id === sid && sameManager(s.manager, manager),
        );

      const status = resolveSessionStatus(liveSession, treeView);
      const display =
        resolvedMap?.[rowKey] ??
        resolveSubjectDisplay(syntheticAssignment, {
          sessionsByMachine,
          sessionSummaries,
          machines: machines as Machine[],
          todos,
          inboxItems: [],
          conversations,
          manager,
          treeView,
        });

      const linkedTodoId = treeView?.node.todo_id || liveSession?.todo?.id || "";
      const linkedTodo = linkedTodoId ? todos.find((td) => td.id === linkedTodoId) : undefined;
      const linkedTodoTitle = linkedTodo?.title || liveSession?.todo?.title || "";
      const dirtyWorktree = Boolean(treeView?.node.workspace.dirty || (treeView?.rollup.dirty_worktrees ?? 0) > 0);
      const noisySource =
        syntheticAssignment.source === "rule" ||
        syntheticAssignment.source === "model" ||
        syntheticAssignment.source === "parent_inherit";
      const displaySource =
        !noisySource && syntheticAssignment.source
          ? filingSourceLabel(syntheticAssignment.source)
          : "";

      const children: UnifiedSessionItem[] = (treeView?.children ?? []).map((childView) => {
        const cmid = childView.node.machine_id;
        const csid = childView.node.session_id;
        const childAssign = assignmentByPair.get(treeLookupKey(cmid, csid));
        return buildFromAssignmentOrTree(cmid, csid, childAssign, childView);
      });

      const searchText = [
        display.title,
        display.subtitle,
        syntheticAssignment.subject_id,
        treeView?.node.workspace.branch,
        treeView?.projection?.full_path,
        linkedTodoTitle,
      ]
        .filter(Boolean)
        .join(" ")
        .toLowerCase();

      const proj = treeView?.projection;
      const folder = proj?.place_label || "";
      const rawHost = proj?.host || "";
      const compactSubtitle =
        proj && (proj.agent || proj.branch)
          ? [folder, rawHost].filter(Boolean).join(" · ") || display.subtitle
          : display.subtitle;

      return {
        key: rowKey,
        machineId: mid,
        sessionId: sid,
        title: display.title,
        subtitle: compactSubtitle,
        route: subjectRoute("session", syntheticAssignment.subject_id, manager),
        status,
        active: isSessionActiveStatus(status),
        activityAt: treeView?.projection?.sort_at || syntheticAssignment.updated_at,
        linkedTodoId: linkedTodoId || undefined,
        linkedTodoTitle: linkedTodoTitle || undefined,
        dirtyWorktree,
        locked: syntheticAssignment.locked,
        sourceLabel: displaySource || undefined,
        sourceTooltip: syntheticAssignment.reason || undefined,
        searchText,
        treeView,
        children,
        branch: treeView?.projection?.branch || treeView?.node.workspace.branch || liveSession?.branch || undefined,
        engine: treeView?.projection?.agent || liveSession?.agent || undefined,
        renderActions: (opts) => (
          <CompactMoveMenu
            stageItems={opts?.stageItems}
            assignment={syntheticAssignment}
            title={display.title}
            projects={projects}
            currentProjectId={project.id}
            busy={movingKey === rowKey}
            onMove={onMove}
          />
        ),
      };
    };

    const items: UnifiedSessionItem[] = [];

    // 1. Start with hierarchical SessionTree children under the project's root node (if present)
    if (projectRoot?.children?.length) {
      for (const childView of projectRoot.children) {
        const mid = childView.node.machine_id;
        const sid = childView.node.session_id;
        const matched = assignmentByPair.get(treeLookupKey(mid, sid));
        items.push(buildFromAssignmentOrTree(mid, sid, matched, childView));
      }
    }

    // 2. Append any remaining filed session assignments not already nested under projectRoot
    for (const a of assignments) {
      if (a.state === "suggested") continue;
      const ref = parseSessionSubjectId(a.subject_id);
      if (!ref) continue;
      const pairKey = treeLookupKey(ref.mid, ref.sid);
      if (seenPairs.has(pairKey)) continue;
      const tv = treeByKey.get(pairKey);
      items.push(buildFromAssignmentOrTree(ref.mid, ref.sid, a, tv));
    }

    items.sort((x, y) => {
      if (x.active !== y.active) return x.active ? -1 : 1;
      const tx = Date.parse(x.activityAt || "") || 0;
      const ty = Date.parse(y.activityAt || "") || 0;
      return ty - tx;
    });

    return { suggestedRows: suggested, unifiedItems: items };
  }, [
    assignments,
    conversations,
    machines,
    manager,
    movingKey,
    onMove,
    project.id,
    projectRoot,
    projects,
    resolvedMap,
    sessionSummaries,
    sessionsByMachine,
    todos,
    treeByKey,
  ]);

  const handleMoveState = async (node: SessionTreeNode, nextState: SessionTreeState) => {
    try {
      await api("/sessions/tree/state", {
        method: "POST",
        json: {
          machine_id: node.machine_id,
          session_id: node.session_id,
          state: nextState,
        },
      });
      onRefresh?.();
    } catch (err) {
      toast(errorText(err), "error");
    }
  };

  const handleSpawnSubmit = async (opts: {
    title: string;
    mode: WorkspaceMode;
    createTodo: boolean;
    path?: string;
  }) => {
    if (!spawnTarget || spawning) return;
    setSpawning(true);
    try {
      const parent = spawnTarget.node;
      await api("/sessions/tree/spawn", {
        method: "POST",
        json: {
          parent_machine_id: parent.machine_id,
          parent_session_id: parent.session_id,
          title: opts.title,
          kind: parent.kind === "project" ? "issue" : "session",
          workspace_mode: opts.mode,
          work_path: opts.path || spawnTarget.path || parent.workspace.path || project.manager_settings?.cwd,
          allow_write: opts.mode === "isolated_worktree",
          create_todo: opts.createTodo,
        },
      });
      setSpawnTarget(null);
      onRefresh?.();
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setSpawning(false);
    }
  };

  const triageSlot =
    suggestedRows.length > 0 ? (
      <div className="border-b border-line bg-accent-tint/35" data-project-sessions-triage>
        <button
          type="button"
          aria-expanded={triageOpen}
          onClick={() => setTriageOpen((v) => !v)}
          className="flex w-full items-center gap-2 px-4 py-2 text-left transition-colors hover:bg-accent-tint/50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
        >
          <span aria-hidden className="inline-flex size-5 shrink-0 items-center justify-center rounded-[6px] bg-surface text-accent-ink shadow-hairline">
            <Icon name="sparkles" size={11} />
          </span>
          <span className="text-[12.5px] font-medium text-ink">{t("projects.sessions_triage_title")}</span>
          <span className={cx(chipClass("accent"), "tabular-nums")}>{suggestedRows.length}</span>
          <Icon
            name="chevronDown"
            size={13}
            className={cx(
              "ml-auto shrink-0 text-ink-3 transition-transform duration-150 motion-reduce:transition-none",
              triageOpen && "rotate-180",
            )}
          />
        </button>
        {triageOpen && (
          <div className="divide-y divide-line border-t border-line">
            {suggestedRows.map((a) => {
              const key = `${a.subject_kind}:${a.subject_id}`;
              const ref = parseSessionSubjectId(a.subject_id);
              const treeView = ref ? treeByKey.get(treeLookupKey(ref.mid, ref.sid)) : undefined;
              return (
                <MemberRow
                  key={key}
                  assignment={a}
                  projects={projects}
                  currentProjectId={project.id}
                  busy={movingKey === key}
                  onMove={onMove}
                  onSuggestion={onSuggestion}
                  resolvedOverride={resolvedMap?.[key]}
                  treeView={treeView}
                />
              );
            })}
          </div>
        )}
      </div>
    ) : null;

  return (
    <>
      <SessionWorkspaceView
        items={unifiedItems}
        triageSlot={triageSlot}
        viewMode={viewMode}
        onViewModeChange={onViewModeChange}
        hasMore={hasMore}
        loadingMore={loadingMore}
        onLoadMore={onLoadMore}
        dormantCount={dormantCount}
        dormantLoaded={dormantLoaded}
        dormantLoading={dormantLoading}
        onLoadDormant={onLoadDormant}
        onMoveState={(node, nextState) => void handleMoveState(node, nextState)}
        onSpawnChild={(parent, meta) =>
          setSpawnTarget({
            node: parent,
            title: meta?.title || parent.title || parent.session_id,
            path: meta?.path || parent.workspace.path,
          })
        }
        onNewSession={
          projectRoot
            ? () =>
                setSpawnTarget({
                  node: projectRoot.node,
                  title: projectRoot.projection?.title || projectRoot.node.title || project.name,
                  path: projectRoot.projection?.full_path || projectRoot.node.workspace.path || project.manager_settings?.cwd,
                })
            : undefined
        }
      />

      <QuickSpawnSessionDialog
        open={Boolean(spawnTarget)}
        parentTitle={spawnTarget?.title || project.name}
        defaultPath={spawnTarget?.path || project.manager_settings?.cwd}
        submitting={spawning}
        onClose={() => setSpawnTarget(null)}
        onSubmit={(opts) => void handleSpawnSubmit(opts)}
      />
    </>
  );
}
