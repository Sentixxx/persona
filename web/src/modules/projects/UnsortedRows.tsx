import { useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { sortAllProjects, type ProjectAssignment, type ProjectRecord, type ProjectSortResult } from "../../lib/projects";
import { Button, Dialog, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { MemberRow, type ResolvedSubject } from "./MemberRow";

interface RowActions {
  projects: readonly ProjectRecord[];
  movingKey: string | null;
  onMove: (row: ProjectAssignment, target: string) => void;
  onSuggestion?: (row: ProjectAssignment, action: "confirm" | "dismiss") => void;
  resolvedMap?: Readonly<Record<string, ResolvedSubject>>;
}

function rowKey(row: Pick<ProjectAssignment, "subject_kind" | "subject_id">): string {
  return `${row.subject_kind}:${row.subject_id}`;
}

function Branch({ row, ...actions }: RowActions & { row: ProjectAssignment }) {
  const [expanded, setExpanded] = useState(false);
  const key = rowKey(row);
  const hasChildren = Boolean(row.children?.length);
  return (
    <li>
      <div className="flex items-center">
        {hasChildren && (
          <button
            type="button"
            className="touch-hit shrink-0 rounded-control p-2 text-ink-3 hover:bg-hover focus-visible:outline-2 focus-visible:outline-accent"
            aria-label={expanded ? t("projects.collapse_subtree") : t("projects.expand_subtree")}
            aria-expanded={expanded}
            onClick={() => setExpanded(!expanded)}
          >
            <Icon name={expanded ? "chevronDown" : "chevronRight"} />
          </button>
        )}
        <div className="min-w-0 flex-1">
          <MemberRow
            assignment={row}
            projects={actions.projects}
            busy={actions.movingKey === key}
            onMove={actions.onMove}
            onSuggestion={actions.onSuggestion}
            resolvedOverride={actions.resolvedMap?.[key]}
          />
        </div>
      </div>
      {expanded && hasChildren && <Branches items={row.children ?? []} nested {...actions} />}
    </li>
  );
}

function Branches({ items, nested, ...actions }: RowActions & { items: readonly ProjectAssignment[]; nested?: boolean }) {
  return (
    <ul className={nested ? "ms-4 border-s border-line ps-2" : "divide-y divide-line"}>
      {items.map((row) => <Branch key={rowKey(row)} row={row} {...actions} />)}
    </ul>
  );
}

export function UnsortedRows({ items, ...actions }: RowActions & { items: readonly ProjectAssignment[] }) {
  const recent = items.filter((row) => !row.older);
  const older = items.filter((row) => row.older);
  return (
    <>
      {recent.length > 0 && <Branches items={recent} {...actions} />}
      {older.length > 0 && (
        <details className="border-t border-line">
          <summary className="touch-hit cursor-pointer px-4 py-3 text-sm font-medium text-ink-2">
            {t("projects.unsorted_older")}
          </summary>
          <Branches items={older} {...actions} />
        </details>
      )}
    </>
  );
}

export function SortAllProjectsButton({ projects, onSorted }: { projects: readonly ProjectRecord[]; onSorted: () => void }) {
  const [preview, setPreview] = useState<ProjectSortResult | null>(null);
  const [working, setWorking] = useState(false);
  const [error, setError] = useState("");
  const projectName = (id: string) => id ? projects.find((project) => project.id === id)?.name ?? id : t("projects.unsorted_title");

  async function sort(dryRun: boolean) {
    setWorking(true);
    setError("");
    try {
      const result = await sortAllProjects(dryRun);
      if (dryRun) {
        setPreview(result);
      } else {
        setPreview(null);
        onSorted();
        toast(t("projects.sort_all_done", { count: result.moved }), "ok");
      }
    } catch (err) {
      if (dryRun) toast(errorText(err), "error");
      else {
        setError(errorText(err));
        onSorted();
      }
    } finally {
      setWorking(false);
    }
  }

  return (
    <>
      <Button size="sm" disabled={working} busy={working && !preview} onClick={() => void sort(true)}>
        {t("projects.sort_all")}
      </Button>
      <Dialog
        open={preview !== null}
        onClose={() => !working && setPreview(null)}
        title={t("projects.sort_all_preview")}
        width={520}
        footer={
          <>
            <Button tone="quiet" disabled={working} onClick={() => setPreview(null)}>{t("common.cancel")}</Button>
            <Button tone="primary" busy={working} disabled={!preview?.moved} onClick={() => void sort(false)}>
              {t("projects.sort_all_confirm")}
            </Button>
          </>
        }
      >
        {preview && (
          <div className="space-y-3 text-sm text-ink-2">
            <p>{t("projects.sort_all_counts", { scanned: preview.scanned, moved: preview.moved })}</p>
            {error && <p role="alert">{error}</p>}
            <ul className="divide-y divide-line">
              {preview.moves.map((move) => (
                <li key={rowKey(move)} className="py-2">
                  <div className="font-medium text-ink">{move.title || t(`projects.fallback_${move.subject_kind === "inbox_item" ? "inbox" : move.subject_kind}`)}</div>
                  <p>{t("projects.sort_all_move", { from: projectName(move.from), to: projectName(move.to) })}</p>
                </li>
              ))}
            </ul>
          </div>
        )}
      </Dialog>
    </>
  );
}
