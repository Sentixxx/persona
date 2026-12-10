import { useCallback, useEffect, useRef, useState } from "react";
import { moduleOn } from "../../core/module-host";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { stampedHeaders, useShownManager } from "../../lib/manager-choice";
import { filePersonalTodoInProject, listProjects, type ProjectRecord } from "../../lib/projects";
import { navigate } from "../../lib/router";
import { onHubEvent, refreshTodos, useStore } from "../../lib/store";
import { createTodo, isClosedForHistory, todoDueText, updateTodo, type Todo } from "../../lib/todos";
import { Button, Dialog, IconButton, Loading } from "../../ui/atoms";
import { inputClass } from "../../views/assistant/parts";

type PersonalTodo = Todo & { due_group?: string };
type PersonalList = { todos: PersonalTodo[]; next_boundary?: string };

function dueLabel(group: string | undefined): string {
  switch (group) {
    case "overdue": return t("todos.personal_due_overdue");
    case "today": return t("todos.personal_due_today");
    case "tomorrow": return t("todos.personal_due_tomorrow");
    case "this_week": return t("todos.personal_due_this_week");
    case "later": return t("todos.personal_due_later");
    default: return "";
  }
}

export function PersonalChecklist({ onToggleSidebar }: { onToggleSidebar?: () => void }) {
  const manager = useShownManager();
  const projectsOn = useStore((state) => moduleOn("projects", state, manager));
  return <Checklist key={manager} manager={manager} projectsOn={projectsOn} onToggleSidebar={onToggleSidebar} />;
}

function Checklist({ manager, projectsOn, onToggleSidebar }: {
  manager: string;
  projectsOn: boolean;
  onToggleSidebar?: () => void;
}) {
  const [rows, setRows] = useState<PersonalTodo[]>();
  const [boundary, setBoundary] = useState<string>();
  const [draft, setDraft] = useState("");
  const [pending, setPending] = useState<string>();
  const [error, setError] = useState("");
  const [filing, setFiling] = useState<PersonalTodo>();
  const [projects, setProjects] = useState<ProjectRecord[]>();
  const [fileError, setFileError] = useState("");
  const request = useRef(0);

  const refresh = useCallback(async () => {
    const rev = ++request.current;
    try {
      const reply = await api<PersonalList>("/todos", { query: { item_type: "personal" }, headers: stampedHeaders(manager) });
      if (rev === request.current) {
        setRows(reply.todos.filter((item) => item.item_type === "personal"));
        setBoundary(reply.next_boundary);
      }
    } catch (err) {
      if (rev === request.current) setError(errorText(err));
    }
  }, [manager]);

  useEffect(() => {
    void refresh();
    const off = onHubEvent("todos", () => { void refresh(); });
    return () => { request.current++; off(); };
  }, [refresh]);

  useEffect(() => {
    if (!boundary) return;
    const ms = Date.parse(boundary) - Date.now();
    if (!Number.isFinite(ms) || ms > 2_147_483_647) return;
    const timer = setTimeout(() => { void refresh(); }, Math.max(ms, 0) + 100);
    return () => clearTimeout(timer);
  }, [boundary, refresh]);

  const update = async (key: string, action: () => Promise<void>) => {
    if (pending) return;
    setPending(key);
    setError("");
    setFileError("");
    try {
      await action();
      await refresh();
      void refreshTodos({ coalesce: true });
    } catch (err) {
      (filing ? setFileError : setError)(errorText(err));
    } finally {
      setPending(undefined);
    }
  };

  const openFiling = async (todo: PersonalTodo) => {
    setFiling(todo);
    setProjects(undefined);
    setFileError("");
    try {
      const list = await listProjects({ headers: stampedHeaders(manager) });
      setProjects(list.filter((project) => project.status === "active"));
    } catch (err) {
      setFileError(errorText(err));
    }
  };

  const row = (item: PersonalTodo) => {
    const closed = isClosedForHistory(item);
    const due = todoDueText(item);
    const group = closed ? "" : dueLabel(item.due_group);
    return (
      <li key={item.id} className="flex flex-wrap items-center gap-2 rounded-control border border-line bg-surface px-3 py-2">
        <label className="flex min-w-0 flex-1 items-start gap-2 text-sm text-ink">
          <input type="checkbox" checked={closed} disabled={!!pending} className="mt-0.5 size-4 accent-accent"
            onChange={() => void update(item.id, async () => {
              const saved = await updateTodo(item.id, { done: !closed }, manager);
              setRows((old) => old?.map((todo) => todo.id === item.id ? { ...todo, ...saved } : todo));
            })} />
          <span className="min-w-0 break-words">
            <span className={closed ? "text-ink-3 line-through" : undefined}>{item.title}</span>
            {due && <span className="mt-0.5 flex flex-wrap gap-x-2 text-xs text-ink-3">
              {group && <span>{group}</span>}
              <time dateTime={item.due_at ?? item.due_date ?? undefined}>{due}</time>
            </span>}
          </span>
        </label>
        {projectsOn && !closed && <Button tone="quiet" size="sm" disabled={!!pending}
          onClick={() => void openFiling(item)}>{t("todos.personal_file")}</Button>}
      </li>
    );
  };

  const open = rows?.filter((todo) => !isClosedForHistory(todo)) ?? [];
  const done = rows?.filter(isClosedForHistory) ?? [];
  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <header className="flex shrink-0 items-center gap-2 border-b border-line bg-surface px-3 py-2 sm:px-4">
        {onToggleSidebar && <IconButton icon="sidebar" label={t("agents-agentsview.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />}
        <IconButton icon="chevronLeft" label={t("todos.title")} onClick={() => navigate({ name: "todos" })} />
        <h1 className="min-w-0 flex-1 truncate text-sm font-semibold text-ink">{t("todos.personal_title")}</h1>
      </header>
      <div className="min-h-0 flex-1 overflow-auto p-4">
        <div className="mx-auto max-w-2xl space-y-4">
          <form className="flex items-center gap-2" onSubmit={(event) => {
            event.preventDefault();
            const title = draft.trim();
            if (!title || pending) return;
            void update("create", async () => {
              const item = await createTodo(title, undefined, undefined, { plan: { item_type: "personal" } });
              setRows((old) => [{ ...item, item_type: "personal" }, ...(old ?? [])]);
              setDraft((old) => old.trim() === title ? "" : old);
            });
          }}>
            <input className={inputClass} value={draft} onChange={(event) => setDraft(event.target.value)}
              aria-label={t("todos.personal_add_hint")} placeholder={t("todos.personal_add_hint")} />
            <Button tone="primary" type="submit" busy={pending === "create"} disabled={!draft.trim() || !!pending}>
              {t("todos.personal_add")}
            </Button>
          </form>
          {error && <div role="alert" className="space-y-2 text-sm text-orange">
            <p>{error}</p>
            <Button tone="secondary" size="sm" onClick={() => { setError(""); void refresh(); }}>{t("todos.retry")}</Button>
          </div>}
          {!rows && !error && <Loading />}
          {rows && open.length === 0 && <p className="text-sm text-ink-3">{t("todos.personal_empty")}</p>}
          {open.length > 0 && <ul className="space-y-2">{open.map(row)}</ul>}
          {done.length > 0 && <details className="space-y-2">
            <summary className="cursor-pointer text-sm font-medium text-ink-2">{t("todos.personal_done")}</summary>
            <ul className="space-y-2">{done.map(row)}</ul>
          </details>}
        </div>
      </div>
      {filing && <Dialog open title={t("todos.personal_file")} onClose={() => { if (!pending) setFiling(undefined); }}>
        <div className="space-y-3">
          <p className="text-sm text-ink-2">{filing.title}</p>
          {fileError && <p role="alert" className="text-sm text-orange">{fileError}</p>}
          {!projects && !fileError && <Loading />}
          {projects?.length === 0 && <p className="text-sm text-ink-3">{t("todos.personal_no_projects")}</p>}
          {projects?.map((project) => (
            <Button key={project.id} tone="secondary" disabled={!!pending} className="w-full justify-start"
              onClick={() => void update(filing.id, async () => {
                await filePersonalTodoInProject(project.id, filing.id, { headers: stampedHeaders(manager) });
                setRows((old) => old?.filter((item) => item.id !== filing.id));
                setFiling(undefined);
              })}>{project.name}</Button>
          ))}
        </div>
      </Dialog>}
    </div>
  );
}
