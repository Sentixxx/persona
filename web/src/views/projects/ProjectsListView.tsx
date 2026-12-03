// First-class Projects list page (docs/assistant/projects.md):
// Shows active/paused projects with status, short description, and member counts by kind,
// a New project action, the Unsorted system entry, and Archived projects folded away.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import {
  countProjectMembers,
  listProjects,
  listUnsortedAssignments,
  partitionProjects,
  tallyAssignments,
  type MemberCounts,
  type ProjectRecord,
} from "../../lib/projects";
import { href, navigate, onLinkClick } from "../../lib/router";
import { Button, Collapse, cx, IconButton, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ListError } from "../../ui/ListError";
import { Empty, IconTile, SectionTitle } from "../assistant/parts";
import { Pill } from "../settings/SettingsParts";
import { ProjectFormDialog } from "./ProjectFormDialog";
import { ProjectsTopTabs } from "./ProjectsTabs";

export interface ProjectsListSnapshot {
  projects: ProjectRecord[];
  counts: Record<string, MemberCounts>;
  unsortedCount: MemberCounts;
}

const COUNT_CONCURRENCY = 4;

export function statusTone(status: string): "green" | "orange" | "accent" | undefined {
  switch (status) {
    case "active":
      return "green";
    case "paused":
      return "orange";
    case "merged":
      return "accent";
    default:
      return undefined;
  }
}

export function statusLabel(status: string): string {
  switch (status) {
    case "active":
      return t("projects.status_active");
    case "paused":
      return t("projects.status_paused");
    case "archived":
      return t("projects.status_archived");
    case "merged":
      return t("projects.status_merged");
    default:
      return status;
  }
}

// A number picks the plural form ("1 session"); "5+" keeps the base text.
function formatCount(n: number, hasMore?: boolean): number | string {
  return hasMore ? `${n}+` : n;
}

export function ProjectsListView({
  onToggleSidebar,
  initialData,
}: {
  onToggleSidebar: () => void;
  /** Optional static snapshot for tests or visual showcases; skips network fetches when provided. */
  initialData?: ProjectsListSnapshot;
}) {
  const [projects, setProjects] = useState<ProjectRecord[] | null>(() => initialData?.projects ?? null);
  const [counts, setCounts] = useState<Record<string, MemberCounts>>(() => initialData?.counts ?? {});
  const [unsortedCount, setUnsortedCount] = useState<MemberCounts | null>(() => initialData?.unsortedCount ?? null);
  const [error, setError] = useState("");
  const [creating, setCreating] = useState(false);
  const [archivedOpen, setArchivedOpen] = useState(false);
  const seq = useRef(0);

  const load = useCallback(async () => {
    if (initialData) return;
    const mine = ++seq.current;
    setError("");
    try {
      const [list, unsortedPage] = await Promise.all([
        listProjects(),
        listUnsortedAssignments({ limit: 100 }).catch(() => ({ assignments: [], next_cursor: undefined })),
      ]);
      if (mine !== seq.current) return;
      setProjects(list);
      setUnsortedCount(tallyAssignments(unsortedPage.assignments, Boolean(unsortedPage.next_cursor)));

      // Fetch per-project member counts progressively with bounded concurrency so the list renders immediately.
      const queue = [...list];
      const workers = Array.from({ length: Math.min(COUNT_CONCURRENCY, queue.length) }, async () => {
        while (queue.length > 0) {
          const item = queue.shift();
          if (!item || mine !== seq.current) return;
          try {
            const tallied = await countProjectMembers(item.id, 100);
            if (mine !== seq.current) return;
            setCounts((prev) => ({ ...prev, [item.id]: tallied }));
          } catch {
            // Leave count omitted for an unreadable project rather than failing the whole list.
          }
        }
      });
      void Promise.all(workers);
    } catch (err) {
      if (mine !== seq.current) return;
      setError(errorText(err));
    }
  }, [initialData]);

  useEffect(() => {
    void load();
  }, [load]);

  const { active, archived } = useMemo(() => partitionProjects(projects ?? []), [projects]);
  const existingIds = useMemo(() => new Set((projects ?? []).map((p) => p.id)), [projects]);
  const hasAnyProjects = (projects?.length ?? 0) > 0;

  return (
    <div className="flex h-full min-h-0 flex-col bg-page">
      <header className="flex h-14 shrink-0 items-center justify-between gap-2 border-b border-line px-3 sm:px-5">
        <div className="flex min-w-0 items-center gap-2">
          <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
          <h1 className="truncate text-[14px] font-semibold text-ink">{t("projects.title")}</h1>
        </div>
        <Button tone="primary" size="sm" icon="plus" className="shrink-0 whitespace-nowrap" onClick={() => setCreating(true)}>
          {t("projects.new_button")}
        </Button>
      </header>

      <ProjectsTopTabs active="projects" />

      <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
        <div className="mx-auto max-w-[820px] px-4 py-6 sm:px-6">
          {error && !projects ? (
            <ListError text={t("projects.load_failed", { error })} onRetry={() => void load()} />
          ) : projects === null ? (
            <div className="py-12">
              <Loading />
            </div>
          ) : !hasAnyProjects ? (
            <div className="space-y-6">
              <div className="rounded-card bg-surface shadow-card">
                <Empty
                  icon="folder"
                  title={t("projects.empty_title")}
                  action={
                    <Button tone="primary" icon="plus" className="whitespace-nowrap" onClick={() => setCreating(true)}>
                      {t("projects.new_button")}
                    </Button>
                  }
                >
                  {t("projects.empty_body")}
                </Empty>
              </div>
              {unsortedCount && unsortedCount.total > 0 && (
                <section aria-label={t("projects.system_section")}>
                  <SectionTitle>{t("projects.system_section")}</SectionTitle>
                  <UnsortedEntryRow count={unsortedCount} />
                </section>
              )}
            </div>
          ) : (
            <div className="space-y-6">
              {error && <ListError text={t("projects.load_failed", { error })} onRetry={() => void load()} />}

              <section aria-label={t("projects.active_section")}>
                <SectionTitle>{t("projects.active_section")}</SectionTitle>
                {active.length === 0 ? (
                  <div className="flex flex-col items-center gap-3 rounded-card bg-surface px-4 py-6 text-center text-[13px] text-ink-3 shadow-card">
                    <p>{t("projects.no_active_projects")}</p>
                    <Button tone="primary" size="sm" icon="plus" className="whitespace-nowrap" onClick={() => setCreating(true)}>
                      {t("projects.new_button")}
                    </Button>
                  </div>
                ) : (
                  <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
                    {active.map((project) => (
                      <ProjectCard key={project.id} project={project} counts={counts[project.id]} />
                    ))}
                  </div>
                )}
              </section>

              <section aria-label={t("projects.system_section")} className="space-y-2.5">
                <SectionTitle>{t("projects.system_section")}</SectionTitle>
                <UnsortedEntryRow count={unsortedCount} />

                <div className="overflow-hidden rounded-card bg-surface shadow-card">
                  <button
                    type="button"
                    aria-expanded={archivedOpen}
                    onClick={() => setArchivedOpen((v) => !v)}
                    className="touch-hit flex min-h-12 w-full items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-hover"
                  >
                    <IconTile icon="archive" tone="muted" />
                    <div className="min-w-0 flex-1">
                      <div className="flex items-center gap-2">
                        <span className="text-[13.5px] font-medium text-ink">{t("projects.archived_title")}</span>
                        <span className="rounded-full bg-field px-2 py-0.5 text-[11.5px] tabular-nums text-ink-3">
                          {archived.length}
                        </span>
                      </div>
                      <p className="mt-0.5 text-[12px] text-ink-3">{t("projects.archived_hint")}</p>
                    </div>
                    <Icon
                      name="chevron"
                      size={15}
                      className={cx("shrink-0 text-ink-3 transition-transform duration-200", archivedOpen && "rotate-180")}
                    />
                  </button>

                  <Collapse open={archivedOpen}>
                    <div className="border-t border-line" inert={!archivedOpen || undefined}>
                      {archived.length === 0 ? (
                        <p className="px-4 py-4 text-[12.5px] text-ink-3">{t("projects.archived_empty")}</p>
                      ) : (
                        <div className="divide-y divide-line">
                          {archived.map((project) => (
                            <ArchivedProjectRow key={project.id} project={project} counts={counts[project.id]} />
                          ))}
                        </div>
                      )}
                    </div>
                  </Collapse>
                </div>
              </section>
            </div>
          )}
        </div>
      </div>

      <ProjectFormDialog
        open={creating}
        onClose={() => setCreating(false)}
        existingIds={existingIds}
        onSaved={(created) => {
          setProjects((prev) => [...(prev ?? []), created]);
          setCounts((prev) => ({ ...prev, [created.id]: { session: 0, todo: 0, inbox_item: 0, total: 0 } }));
          navigate({ name: "projects", id: created.id });
        }}
      />
    </div>
  );
}

function ProjectCard({ project, counts }: { project: ProjectRecord; counts?: MemberCounts }) {
  const to = { name: "projects" as const, id: project.id };
  return (
    <a
      href={href(to)}
      onClick={(e) => onLinkClick(e, to)}
      data-project-card={project.id}
      className="group flex flex-col justify-between gap-3 rounded-card bg-surface p-4 shadow-card transition-[background-color,box-shadow] hover:bg-hover/50 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
    >
      <div className="space-y-1.5">
        <div className="flex items-start gap-2.5">
          <IconTile icon="folder" tone={project.status === "paused" ? "muted" : "accent"} />
          <div className="min-w-0 flex-1">
            <div className="flex items-center gap-2">
              <span className="min-w-0 truncate text-[14px] font-semibold text-ink group-hover:text-accent-ink">
                {project.name}
              </span>
              <Pill tone={statusTone(project.status)}>{statusLabel(project.status)}</Pill>
            </div>
            {project.description && (
              <p className="mt-1 line-clamp-2 text-[12.5px] leading-relaxed text-ink-2">{project.description}</p>
            )}
          </div>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-t border-line pt-2.5 text-[12px] tabular-nums text-ink-3">
        <span className="inline-flex items-center gap-1">
          <Icon name="agent" size={13} />
          {t("projects.count_sessions", { count: counts ? formatCount(counts.session, counts.sessionHasMore ?? counts.hasMore) : "–" })}
        </span>
        <span className="inline-flex items-center gap-1">
          <Icon name="todo" size={13} />
          {t("projects.count_todos", { count: counts ? formatCount(counts.todo, counts.todoHasMore ?? counts.hasMore) : "–" })}
        </span>
        <span className="inline-flex items-center gap-1">
          <Icon name="inbox" size={13} />
          {t("projects.count_inbox", { count: counts ? formatCount(counts.inbox_item, counts.inboxHasMore ?? counts.hasMore) : "–" })}
        </span>
      </div>
    </a>
  );
}

function UnsortedEntryRow({ count }: { count: MemberCounts | null }) {
  const to = { name: "projects" as const, id: "unsorted" };
  return (
    <a
      href={href(to)}
      onClick={(e) => onLinkClick(e, to)}
      data-project-system="unsorted"
      className="touch-hit flex min-h-12 items-center gap-3 rounded-card bg-surface px-4 py-3 shadow-card transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-accent"
    >
      <IconTile icon="inbox" tone={count && count.total > 0 ? "orange" : "muted"} />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2">
          <span className="text-[13.5px] font-medium text-ink">{t("projects.unsorted_title")}</span>
          {count !== null && (
            <span
              className={cx(
                "rounded-full px-2 py-0.5 text-[11.5px] font-medium tabular-nums",
                count.total > 0 ? "bg-field text-attention" : "bg-field text-ink-3",
              )}
            >
              {formatCount(count.total, count.hasMore)}
            </span>
          )}
        </div>
        <p className="mt-0.5 text-[12px] text-ink-3">{t("projects.unsorted_hint")}</p>
      </div>
      <Icon name="chevronRight" size={15} className="shrink-0 text-ink-3" />
    </a>
  );
}

function ArchivedProjectRow({ project, counts }: { project: ProjectRecord; counts?: MemberCounts }) {
  const to = { name: "projects" as const, id: project.id };
  return (
    <a
      href={href(to)}
      onClick={(e) => onLinkClick(e, to)}
      data-project-archived={project.id}
      className="touch-hit flex min-h-12 items-center gap-3 px-4 py-2.5 transition-colors hover:bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-accent"
    >
      <Icon name="folder" size={15} className="shrink-0 text-ink-3" />
      <div className="min-w-0 flex-1">
        <div className="flex items-center gap-2">
          <span className="min-w-0 truncate text-[13px] font-medium text-ink-2">{project.name}</span>
          <Pill tone={statusTone(project.status)}>{statusLabel(project.status)}</Pill>
        </div>
        {project.description && <p className="mt-0.5 truncate text-[12px] text-ink-3">{project.description}</p>}
      </div>
      {counts && (
        <span className="shrink-0 text-[11.5px] tabular-nums text-ink-3">
          {t("projects.archived_total", { count: formatCount(counts.total, counts.hasMore) })}
        </span>
      )}
      <Icon name="chevronRight" size={14} className="shrink-0 text-ink-3" />
    </a>
  );
}
