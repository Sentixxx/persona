// Bidirectional link panel inside TodoDetail connecting an Assistant Todo to a SessionTree Issue node.
// Talks directly to /api/v1/sessions/tree* without importing any feature module (respects Core boundary).
import { useCallback, useEffect, useMemo, useState } from "react";
import { api, errorText } from "../../../lib/api";
import { baseName } from "../../../lib/format";
import { navigate } from "../../../lib/router";
import type {
  SessionTreeNode,
  SessionTreeTodoResponse,
  SessionTreeView,
} from "../../../lib/session-tree-wire";
import { onHubEvent, refreshTodos, useStore } from "../../../lib/store";
import { byTime } from "../../../lib/times";
import type { Todo } from "../../../lib/todos";
import type { Machine, Session } from "../../../lib/types";
import { Button, cx, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";

interface BoundMatch {
  node: SessionTreeNode;
  root: SessionTreeNode;
  routePath: string;
}

const STATE_TEXT: Record<string, string> = {
  active: "进行中",
  waiting: "等待中",
  in_review: "待审查",
  needs_you: "等你处理",
  completed: "已完成",
  failed: "已失败",
  canceled: "已取消",
};

const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const HEX_ID_RE = /^[0-9a-f]{24,}$/i;

interface LookupContext {
  sessions?: Record<string, Session[]>;
  sessionSummaries?: Session[];
  machines?: Machine[];
}

function encodeSeg(n: Pick<SessionTreeNode, "machine_id" | "session_id">): string {
  return `${n.machine_id}~${n.session_id}`;
}

function shortSessionId(sessionId: string): string {
  const trimmed = sessionId.trim();
  return trimmed.length > 8 ? trimmed.slice(0, 8) : trimmed;
}

function isOpaqueSessionTitle(candidate: string | undefined, sessionId: string): boolean {
  const value = candidate?.trim() ?? "";
  if (!value) return true;
  if (value === sessionId.trim()) return true;
  return UUID_RE.test(value) || HEX_ID_RE.test(value);
}

function findLiveSession(
  node: Pick<SessionTreeNode, "machine_id" | "session_id" | "resume_handle">,
  ctx?: LookupContext,
): Session | undefined {
  if (!ctx) return undefined;
  const sid = node.resume_handle || node.session_id;
  const byMachine = ctx.sessions?.[node.machine_id];
  if (byMachine) {
    const hit = byMachine.find((s) => s.session_id === sid || s.session_id === node.session_id);
    if (hit) return hit;
  }
  return ctx.sessionSummaries?.find(
    (s) => s.machine_id === node.machine_id && (s.session_id === sid || s.session_id === node.session_id),
  );
}

function machineDisplayName(machineId: string, ctx?: LookupContext): string {
  const found = ctx?.machines?.find((m) => m.id === machineId);
  return found?.name?.trim() || machineId;
}

function truncateText(text: string, maxLen: number): string {
  const single = text.replace(/\s+/g, " ").trim();
  if (single.length <= maxLen) return single;
  return `${single.slice(0, maxLen - 1)}…`;
}

export function resolveNodeDisplayTitle(
  node: Pick<SessionTreeNode, "machine_id" | "session_id" | "resume_handle" | "title" | "workspace">,
  ctx?: LookupContext,
): string {
  const live = findLiveSession(node, ctx);
  if (!isOpaqueSessionTitle(live?.title, node.session_id)) {
    return truncateText(live!.title!, 72);
  }
  if (!isOpaqueSessionTitle(node.title, node.session_id)) {
    return truncateText(node.title!, 72);
  }
  const folder = baseName(live?.workspace_cwd || live?.cwd || node.workspace?.path || node.workspace?.base_cwd || "");
  if (folder) {
    return `${folder} (${shortSessionId(node.session_id)})`;
  }
  return `未命名会话 (${shortSessionId(node.session_id)})`;
}

export function resolveRootOption(
  tv: SessionTreeView,
  ctx?: LookupContext,
): { title: string; hasReadableTitle: boolean; optionLabel: string } {
  const n = tv.node;
  const p = tv.projection;
  const live = findLiveSession(n, ctx);

  const rawTitle =
    (!isOpaqueSessionTitle(live?.title, n.session_id) ? live?.title : undefined) ||
    (!isOpaqueSessionTitle(p?.title, n.session_id) ? p?.title : undefined) ||
    (!isOpaqueSessionTitle(n.title, n.session_id) ? n.title : undefined);

  const place =
    p?.project_name?.trim() ||
    p?.place_label?.trim() ||
    p?.project_label?.trim() ||
    baseName(p?.full_path || live?.workspace_cwd || live?.cwd || n.workspace?.path || n.workspace?.base_cwd || "");

  const preview = p?.preview?.trim() || n.description?.trim() || "";

  let title = "";
  let hasReadableTitle = false;
  if (rawTitle) {
    title = truncateText(rawTitle, 64);
    hasReadableTitle = true;
  } else if (place) {
    title = `${truncateText(place, 48)} (${shortSessionId(n.session_id)})`;
    hasReadableTitle = true;
  } else if (preview) {
    title = truncateText(preview, 48);
    hasReadableTitle = true;
  } else {
    title = `未命名会话 (${shortSessionId(n.session_id)})`;
  }

  const prefix = n.kind === "project" ? "[项目] " : "";
  const parts: string[] = [`${prefix}${title}`];
  if (place && place !== title && !title.includes(place)) {
    parts.push(truncateText(place, 32));
  }
  const machineLabel = machineDisplayName(n.machine_id, ctx);
  if (machineLabel) {
    parts.push(machineLabel);
  }
  const dirCount = n.directories?.length ?? 0;
  const suffix = dirCount > 0 ? ` [${dirCount} 目录]` : "";
  return {
    title,
    hasReadableTitle,
    optionLabel: `${parts.join(" · ")}${suffix}`,
  };
}

export function TodoSessionIssueSection({ todo, open }: { todo: Todo; open: boolean }) {
  const sessions = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const machines = useStore((s) => s.machines);
  const lookupCtx = useMemo<LookupContext>(
    () => ({ sessions, sessionSummaries, machines }),
    [sessions, sessionSummaries, machines],
  );
  const [bound, setBound] = useState<BoundMatch[]>([]);
  const [roots, setRoots] = useState<SessionTreeView[]>([]);
  const [rootsLoaded, setRootsLoaded] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [pickerOpen, setPickerOpen] = useState(false);
  const [parentKey, setParentKey] = useState("");
  const [workPath, setWorkPath] = useState("");
  const [allowWrite, setAllowWrite] = useState(false);
  const [busy, setBusy] = useState(false);

  const loadBound = useCallback(async () => {
    try {
      const res = await api<SessionTreeTodoResponse>(`/sessions/tree?todo_id=${encodeURIComponent(todo.id)}`);
      const matches = res.matches ?? [];
      if (matches.length > 0) {
        setBound(
          matches.map((m) => {
            const chain = m.ancestors && m.ancestors.length > 0 ? m.ancestors : [m.node];
            return {
              node: m.node,
              root: m.root,
              routePath: `/session-tree/${chain.map(encodeSeg).join("/")}`,
            };
          }),
        );
      } else if (res.nodes && res.nodes.length > 0) {
        // Legacy fallback when an older server returns nodes without matches.
        setBound(
          res.nodes.map((n) => ({
            node: n,
            root: n,
            routePath: `/session-tree/${encodeSeg(n)}`,
          })),
        );
      } else {
        setBound([]);
      }
    } catch {
      setBound([]);
    } finally {
      setLoaded(true);
    }
  }, [todo.id]);

  const loadRoots = useCallback(async () => {
    try {
      const res = await api<{ trees?: SessionTreeView[] }>("/sessions/tree?scope=trees&limit=50");
      setRoots(res.trees ?? []);
    } catch {
      setRoots([]);
    } finally {
      setRootsLoaded(true);
    }
  }, []);

  useEffect(() => {
    setPickerOpen(false);
    setWorkPath("");
    void loadBound();
    const off = onHubEvent("session_tree", () => {
      void loadBound();
    });
    return off;
  }, [todo.id, loadBound]);

  // Prefer project roots and directory-configured sessions first, then readable recent sessions.
  const sortedRoots = useMemo(
    () =>
      roots
        .map((tv) => ({
          tv,
          resolved: resolveRootOption(tv, lookupCtx),
          isProject: tv.node.kind === "project" || (tv.node.directories?.length ?? 0) > 0,
          sortTime: tv.projection?.sort_at || tv.node.updated_at || tv.node.created_at || "",
        }))
        .sort((a, b) => {
          if (a.isProject !== b.isProject) return a.isProject ? -1 : 1;
          if (a.resolved.hasReadableTitle !== b.resolved.hasReadableTitle) {
            return a.resolved.hasReadableTitle ? -1 : 1;
          }
          const timeCmp = byTime(b.sortTime, a.sortTime);
          if (timeCmp !== 0) return timeCmp;
          return a.resolved.title.localeCompare(b.resolved.title);
        }),
    [roots, lookupCtx],
  );

  useEffect(() => {
    if (!parentKey && sortedRoots.length > 0) {
      const first = sortedRoots[0]!.tv.node;
      setParentKey(`${first.machine_id}::${first.session_id}`);
    }
  }, [sortedRoots, parentKey]);

  const selectedEntry = useMemo(() => {
    const [mid, sid] = parentKey.split("::");
    return sortedRoots.find((item) => item.tv.node.machine_id === mid && item.tv.node.session_id === sid) ?? null;
  }, [sortedRoots, parentKey]);
  const selectedRoot = selectedEntry?.tv.node ?? null;

  const handleAttachIssue = async () => {
    if (!selectedRoot) return;
    setBusy(true);
    try {
      const trimmed = workPath.trim();
      await api("/sessions/tree/spawn", {
        method: "POST",
        json: {
          parent_machine_id: selectedRoot.machine_id,
          parent_session_id: selectedRoot.session_id,
          kind: "issue",
          title: todo.title,
          description: todo.notes || undefined,
          todo_id: todo.id,
          create_worktree: allowWrite,
          workspace: {
            mode: allowWrite ? "isolated_worktree" : "shared_ro",
            path: trimmed || undefined,
            base_cwd: trimmed || undefined,
            auto_commit: false,
          },
          policy: {
            allow_write: allowWrite,
            allow_outbound: false,
          },
        },
      });
      toast(`已挂载到「${selectedEntry?.resolved.title || resolveNodeDisplayTitle(selectedRoot, lookupCtx)}」作为 Issue`);
      setPickerOpen(false);
      setWorkPath("");
      await Promise.all([loadBound(), refreshTodos()]);
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setBusy(false);
    }
  };

  const handleUnbind = async (node: SessionTreeNode) => {
    setBusy(true);
    try {
      await api("/sessions/tree/config", {
        method: "PUT",
        json: {
          machine_id: node.machine_id,
          session_id: node.session_id,
          todo_id: "",
        },
      });
      toast("已解除待办与 Issue 会话的绑定");
      await Promise.all([loadBound(), refreshTodos()]);
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setBusy(false);
    }
  };

  if (!loaded || (bound.length === 0 && !open)) {
    return null;
  }

  return (
    <div className="mt-5" data-testid="todo-session-issue-section">
      <div className="mb-2 flex items-center justify-between gap-2">
        <span className="text-[11.5px] font-medium tracking-[0.04em] text-ink-3">
          关联项目会话 / Issue{bound.length > 0 ? ` (${bound.length})` : ""}
        </span>
        {open && !pickerOpen && (
          <button
            type="button"
            onClick={() => {
              setPickerOpen(true);
              if (!rootsLoaded) void loadRoots();
            }}
            className="text-[12px] font-medium text-accent-ink hover:underline"
          >
            + 挂载到项目会话为 Issue
          </button>
        )}
      </div>

      {bound.length > 0 && (
        <div className="space-y-2">
          {bound.map((m) => (
            <div
              key={`${m.node.machine_id}/${m.node.session_id}`}
              className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-surface px-3 py-2.5 text-[12.5px]"
            >
              <div className="min-w-0 flex-1">
                <div className="flex flex-wrap items-center gap-1.5">
                  <Icon name="workflow" size={13} className="shrink-0 text-accent" />
                  <span className="truncate font-semibold text-ink">{resolveNodeDisplayTitle(m.node, lookupCtx)}</span>
                  <span className="rounded bg-field px-1.5 py-0.5 text-[10.5px] text-ink-2">
                    {STATE_TEXT[m.node.state] ?? m.node.state}
                  </span>
                  {m.root.session_id !== m.node.session_id && (
                    <span className="truncate text-[11px] text-ink-3">
                      所属：{resolveNodeDisplayTitle(m.root, lookupCtx)}
                    </span>
                  )}
                </div>
                <div className="mt-0.5 truncate font-mono text-[11px] text-ink-3">
                  {m.node.machine_id} · {m.node.workspace.path || "无目录对话"}
                </div>
              </div>
              <div className="flex shrink-0 items-center gap-1.5">
                <Button size="sm" tone="secondary" onClick={() => navigate(m.routePath)}>
                  打开 Issue 看板
                </Button>
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => void handleUnbind(m.node)}
                  className="px-1.5 text-[11.5px] text-ink-3 hover:text-red"
                >
                  解绑
                </button>
              </div>
            </div>
          ))}
        </div>
      )}

      {pickerOpen && selectedRoot && (
        <div className="mt-2 space-y-2.5 rounded-control border border-line bg-surface p-3 text-[12.5px]">
          <label className="block text-[11.5px] text-ink-3">
            目标项目 / 父会话
            <select
              value={parentKey}
              onChange={(e) => {
                setParentKey(e.target.value);
                setWorkPath("");
              }}
              className="mt-1 h-8 w-full rounded-control bg-field px-2.5 text-[12.5px] text-ink outline-none focus:ring-1 focus:ring-accent"
            >
              {sortedRoots.map(({ tv, resolved }) => (
                <option
                  key={`${tv.node.machine_id}::${tv.node.session_id}`}
                  value={`${tv.node.machine_id}::${tv.node.session_id}`}
                >
                  {resolved.optionLabel}
                </option>
              ))}
            </select>
          </label>

          <div className="space-y-1.5">
            <label className="block text-[11.5px] text-ink-3">
              物理工作目录（可选，与逻辑归属解耦）
              <input
                value={workPath}
                onChange={(e) => setWorkPath(e.target.value)}
                placeholder="留空为无目录对话，或点选项目目录 / 填任意路径"
                className="mt-1 h-8 w-full rounded-control bg-field px-2.5 font-mono text-[12px] text-ink outline-none focus:ring-1 focus:ring-accent"
              />
            </label>
            {(selectedRoot.directories?.length ?? 0) > 0 && (
              <div className="flex flex-wrap items-center gap-1 text-[11px]">
                <button
                  type="button"
                  onClick={() => setWorkPath("")}
                  className={cx(
                    "rounded-control border px-2 py-0.5",
                    workPath === "" ? "border-accent bg-field text-ink" : "border-line text-ink-3 hover:border-accent",
                  )}
                >
                  无目录
                </button>
                {selectedRoot.directories!
                  .filter((d) => d.machine_id === selectedRoot.machine_id)
                  .map((d, idx) => (
                    <button
                      key={`${d.path}-${idx}`}
                      type="button"
                      onClick={() => setWorkPath(d.path)}
                      className={cx(
                        "rounded-control border px-2 py-0.5 font-mono",
                        workPath === d.path ? "border-accent bg-field text-ink" : "border-line text-ink-3 hover:border-accent",
                      )}
                    >
                      {d.role === "primary" ? "主目录" : d.label || "副目录"}: {d.path}
                    </button>
                  ))}
              </div>
            )}
          </div>

          <div className="flex flex-wrap items-center justify-between gap-2 pt-1">
            <label className="inline-flex cursor-pointer items-center gap-1.5 text-[11.5px] text-ink-2">
              <input
                type="checkbox"
                checked={allowWrite}
                onChange={(e) => setAllowWrite(e.target.checked)}
              />
              允许写代码（创建隔离工作树）
            </label>
            <div className="flex items-center gap-1.5">
              <Button size="sm" tone="secondary" onClick={() => setPickerOpen(false)}>
                取消
              </Button>
              <Button size="sm" tone="primary" busy={busy} onClick={() => void handleAttachIssue()}>
                创建 Issue 会话
              </Button>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
