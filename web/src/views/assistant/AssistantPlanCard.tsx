import { lazy, Suspense, useId, useState, type Dispatch, type ReactNode, type SetStateAction } from "react";
import { ApiError } from "../../lib/api";
import {
  dismissPlan,
  planUltracodeToSend,
  startPlan,
  useFeed,
  type PlanTask,
  type TaskPlan,
  type TaskWorkspace,
} from "../../lib/feed";
import { openTask } from "../../lib/handoff";
import { parsePlanStartReason } from "../../lib/plan-start-wire";
import { getState, hubHas, useStore } from "../../lib/store";
import { useStoreRows } from "../../lib/store-rows";
import type { Machine } from "../../lib/types";
import { namedLauncher, providerIdNote, providerTitle, useProviderNames } from "../../lib/provider-names";
import { useChosenManager, useLinkManager } from "../../lib/manager-choice";
import { machineStartBlocked, planOffersUltracode, ULTRACODE_FEATURE } from "../../lib/ultracode";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { UltracodeChip } from "../chat/Ultracode";
import { formatList, t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { TaskWorkspaceEditor, TaskWorkspaceLine } from "./TaskWorkspace";

// The plan's brief and editor remain separate intent-loaded chunks inside this on-demand card implementation.
const PlanBrief = lazy(() => import("./TaskBrief").then((m) => ({ default: m.PlanBrief })));
const PlanEditDialog = lazyPage(() => import("./PlanEdit").then((m) => m.PlanEditDialog));

const PERMISSION: Record<string, string> = { acceptEdits: t("assistant-tasks.perm_accept_edits"), plan: t("assistant-tasks.perm_plan"), auto: t("assistant-tasks.perm_auto"), bypassPermissions: t("assistant-tasks.perm_bypass"), default: t("assistant-tasks.perm_default") };

/** A task of a started plan that did not start: why. */
function PlanTaskFailed({ task }: { task: PlanTask }) {
  // A blank reason from the hub would leave the sentence hanging after the colon (#4809).
  const error = task.error?.trim() || t("assistant-tasks.unknown_reason");
  return <span className="text-red">{t("assistant-tasks.plan_task_failed", { title: task.title, error })}</span>;
}

/** Why each task's computer can't start with ultracode (#12; a known Claude Code too old), "" where it can; undefined
 *  where the hub has no ultracode, and the card shows none. Nothing is read for a plan no longer open. */
function usePlanUltracodeBlocked(plan: TaskPlan): string[] | undefined {
  const open = plan.state === "open";
  const offered = useStore((s) => open && hubHas(s.features, ULTRACODE_FEATURE));
  const rows = useStoreRows((s) => (open ? plan.tasks.map((task) => ({ why: machineStartBlocked(s, task.machine) })) : []));
  return offered ? rows.map((r) => r.why) : undefined;
}

/** A computer can't start with ultracode now (what Start sends checks it as it goes). */
const ultracodeBlockedNow = (machine: string) => Boolean(machineStartBlocked(getState(), machine));

/** What "Start these directly" remembers, said on the card (#8095): each task that changes files, by its computer and
 *  folder; the remembered kind then covers that folder's subfolders too. "" when every task only reads: those start
 *  without asking anyway, so there is nothing to remember. */
export function rememberScope(tasks: PlanTask[], machines: Machine[]): string {
  const places = [...new Set(tasks.filter((task) => !task.readonly).map((task) =>
    t("assistant-tasks.plan_remember_place", { machine: machines.find((m) => m.id === task.machine)?.name ?? task.machine, directory: task.cwd })))];
  return places.length ? t("assistant-tasks.plan_remember", { places: formatList(places) }) : "";
}

/** A current hub names the uncovered writable tasks; an unknown gate fails closed. No start field means an older hub. */
function rememberTasks(plan: TaskPlan): PlanTask[] {
  if (!plan.start) return plan.tasks;
  if (parsePlanStartReason(plan.start.reason) !== "start_authorization") return [];
  const offered = new Set(plan.start.remember ?? []);
  return plan.tasks.filter((_, index) => offered.has(index));
}

/** The scheduled task whose own run planned this (#8045), named for the card's "Let … start these by itself"; null for
 *  every other plan, which the card draws as before. */
export function planSchedule(plan: TaskPlan): { id: string; name: string } | null {
  const task = plan.tasks.find((task) => task.schedule);
  if (!task?.schedule) return null;
  return { id: task.schedule, name: task.schedule_title?.trim() || t("assistant-tasks.plan_schedule_unnamed") };
}

type PlanCardViewProps = {
  plan: TaskPlan;
  remember: boolean;
  scheduleGrant: boolean;
  editing: boolean;
  ultraChoice: Record<number, boolean>;
  workspaceChoice: Record<number, TaskWorkspace>;
  setRemember: Dispatch<SetStateAction<boolean>>;
  setScheduleGrant: Dispatch<SetStateAction<boolean>>;
  setEditing: Dispatch<SetStateAction<boolean>>;
  setUltraChoice: Dispatch<SetStateAction<Record<number, boolean>>>;
  setWorkspaceChoice: Dispatch<SetStateAction<Record<number, TaskWorkspace>>>;
  numberClass: string;
  rememberClass: string;
  rule?: ReactNode;
};

/** The loaded implementation. Tasks.tsx owns all useState values above this boundary and keeps them while this chunk
 *  is pending; this component only reads the stores and draws the same card as before the split. */
export function PlanCardView({ plan, remember, scheduleGrant, editing, ultraChoice, workspaceChoice, setRemember, setScheduleGrant, setEditing, setUltraChoice, setWorkspaceChoice, numberClass, rememberClass, rule }: PlanCardViewProps) {
  const busy = useFeed((s) => s.busy[plan.id]);
  const machines = useStore((s) => s.machines);
  const grantId = useId();
  const blocked = usePlanUltracodeBlocked(plan);
  const [overlap, setOverlap] = useState<{ message: string; todoId: string; todoUrl: string } | null>(null);
  if (plan.state !== "open") {
    const failed = plan.tasks.filter((t) => t.error);
    return (
      <div className="flex flex-col gap-1 text-meta text-ink-2">
        <span className="flex items-center gap-1.5">
          <Icon name={plan.state === "started" ? "check" : "x"} size={13} />
          {plan.state === "started" ? t("assistant-tasks.plan_started", { count: plan.tasks.length }) : t("assistant-tasks.plan_dismissed", { count: plan.tasks.length })}
        </span>
        {failed.map((task) => (
          <PlanTaskFailed key={task.title} task={task} />
        ))}
        {plan.tasks.map((task, i) => <TaskWorkspaceLine key={i} task={task} />)}
      </div>
    );
  }
  const openOverlapTarget = (todoId: string, todoUrl: string) => {
    if (todoId) openTask(todoId);
    else if (todoUrl) window.open(todoUrl, "_blank", "noopener,noreferrer");
  };
  const run = (f: () => Promise<void>) => {
    setOverlap(null);
    return f().catch((e) => {
      if (e instanceof ApiError && e.code === "plan_overlap") {
        const todoId = typeof e.body.todo_id === "string" ? e.body.todo_id.trim() : "";
        const rawUrl = typeof e.body.todo_url === "string" ? e.body.todo_url.trim() : "";
        const todoUrl = /^(\/todos\/|https?:\/\/)/i.test(rawUrl) ? rawUrl : "";
        setOverlap({ message: e.message, todoId, todoUrl });
        const action = todoId || todoUrl
          ? { label: t("assistant-tasks.open_task"), run: () => openOverlapTarget(todoId, todoUrl) }
          : undefined;
        toast(e.message, "error", action);
        return;
      }
      toast(t("assistant-tasks.start_failed", { error: String(e instanceof Error ? e.message : e) }), "error");
    });
  };
  // each task's choice, the card's own else the assistant's: the chip draws it (off where the computer can't), "Edit"
  // opens with it (so a task moved there to a computer that can has it again), and Start sends it, off where it can't
  const ultracode = plan.tasks.map((task, i) => ultraChoice[i] ?? task.ultracode === true);
  const editedPlan = { ...plan, tasks: plan.tasks.map((task, i) => workspaceChoice[i] === undefined ? task : { ...task, workspace: workspaceChoice[i], workspace_resolved: undefined }) };
  const scope = rememberScope(rememberTasks(editedPlan), machines);
  const rememberStart = remember && scope !== "";
  // A hard start gate withdraws only tasks.trust; the scheduled task's independent grant still covers every writable task.
  const schedule = rememberScope(editedPlan.tasks, machines) ? planSchedule(plan) : null;
  const grant = Boolean(schedule) && scheduleGrant;
  const startEdits = () => {
    const edits = planUltracodeToSend(plan, ultracode, ultracodeBlockedNow) ?? plan.tasks.map(() => ({}));
    const all = edits.map((e, i) => workspaceChoice[i] === undefined ? e : { ...e, workspace: workspaceChoice[i] });
    return all.some((e) => Object.keys(e).length) ? all : undefined;
  };
  return (
    // an open plan may carry a suggested rule: its line goes under the card (#5802)
    <>
    <div className="flex flex-col gap-3 rounded-card bg-surface p-4 shadow-card">
      <div className="flex items-center gap-1.5 text-label font-medium text-ink-2">
        <Icon name="list" size={13} />
        {plan.tasks.length > 1 ? t("assistant-tasks.plan_split", { count: plan.tasks.length }) : t("assistant-tasks.plan_single")}
      </div>
      {editedPlan.tasks.map((t, i) => (
        <div key={i} className="flex min-w-0 flex-col gap-2">
          <PlanTaskRow n={i + 1} task={t} numbered={plan.tasks.length > 1} numberClass={numberClass} ultra={blocked && planOffersUltracode(t) ? { on: ultracode[i], blocked: blocked[i], usesDefault: !ultracode[i] && t.ultracode === undefined } : undefined} busy={busy} onUltra={(on) => setUltraChoice((c) => ({ ...c, [i]: on }))} />
          <TaskWorkspaceEditor plan={editedPlan} index={i} disabled={busy} onChange={(workspace) => setWorkspaceChoice((c) => ({ ...c, [i]: workspace }))} />
        </div>
      ))}
      {scope && <label className={cx("flex cursor-pointer items-center gap-2", rememberClass, "text-ink-2")}>
        <input type="checkbox" checked={remember} onChange={(e) => setRemember(e.target.checked)} className="accent-[var(--accent)]" />
        {scope}
      </label>}
      {schedule && <div className="grid grid-cols-[auto_1fr] items-center gap-x-2 gap-y-0.5">
        <input id={grantId} type="checkbox" checked={scheduleGrant} onChange={(e) => setScheduleGrant(e.target.checked)} aria-describedby={`${grantId}-note`} className="accent-[var(--accent)]" />
        <label htmlFor={grantId} className="cursor-pointer text-label text-ink-2">{t("assistant-tasks.plan_schedule_grant", { name: schedule.name })}</label>
        <p id={`${grantId}-note`} className="col-start-2 text-label text-ink-3">{t("assistant-tasks.plan_schedule_grant_note")}</p>
      </div>}
      {overlap && (
        <div role="alert" data-plan-overlap className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-red-tint px-3 py-2 text-label text-red">
          <span className="min-w-0 flex-1">{overlap.message}</span>
          {(overlap.todoId || overlap.todoUrl) && (
            <button
              type="button"
              data-plan-overlap-open
              onClick={() => openOverlapTarget(overlap.todoId, overlap.todoUrl)}
              className="shrink-0 font-semibold underline underline-offset-2 hover:opacity-80"
            >
              {t("assistant-tasks.open_task")}
            </button>
          )}
        </div>
      )}
      {/* Start stays in reach (#3822): a card taller than the tray it scrolls in (several tasks, an opened brief) keeps
          its buttons at the tray's bottom edge; a card that fits looks as it did (the padding it takes it gives back) */}
      <div data-plan-actions className="sticky bottom-0 z-[1] -mx-4 -mt-2 -mb-4 flex gap-2 rounded-b-card bg-surface px-4 pt-2 pb-4">
        <Button tone="accent" busy={busy} onClick={() => run(() => startPlan(plan, rememberStart, startEdits(), grant))} className="flex-1">
          {plan.tasks.length > 1 ? t("assistant-tasks.plan_start_n", { count: plan.tasks.length }) : t("assistant-tasks.plan_start")}
        </Button>
        <Button disabled={busy} onClick={() => setEditing(true)}>
          {t("assistant-tasks.plan_edit")}
        </Button>
        <Button disabled={busy} onClick={() => run(() => dismissPlan(plan))}>
          {t("assistant-tasks.plan_dismiss")}
        </Button>
      </div>
      {editing && <Suspense fallback={<Loading />}>
        <PlanEditDialog
          plan={editedPlan}
          original={plan}
          ultracode={ultracode}
          onClose={() => setEditing(false)}
          onStart={(edits) => {
            setEditing(false);
            void run(() => startPlan(plan, rememberStart, edits, grant));
          }}
        />
      </Suspense>}
    </div>
    {rule}
    </>
  );
}

function planDispatchReason(dispatch: PlanTask["dispatch"]): string {
  if (dispatch?.quota_note) return dispatch.quota_note;
  if (!dispatch || !dispatch.reason || dispatch.reason === "only") return "";
  const rawArgs = dispatch.args ?? {};
  const args: Record<string, string | number> = {};
  for (const [k, v] of Object.entries(rawArgs)) {
    if (typeof v === "string" || typeof v === "number") args[k] = v;
  }
  // dispatch.candidate is the 0-based index into the tier's candidates (the same index as /candidates); people count from 1
  const candidate = typeof dispatch.candidate === "number" && dispatch.candidate >= 0 ? dispatch.candidate + 1 : 1;
  const tier = args.tier ?? dispatch.tier ?? "";
  const base: Record<string, string | number> = { ...args, tier, candidate };
  const detail = args.detail ?? args.cause ?? args.provider ?? "";

  switch (dispatch.reason) {
    case "first":
      return t("assistant-tasks.dispatch_reason_first", base);
    case "score":
      if (args.minutes !== undefined && args.first_pass !== undefined && args.headroom !== undefined) {
        return t("assistant-tasks.dispatch_reason_score", base);
      }
      return t("assistant-tasks.dispatch_reason_score_short", base);
    case "quota":
      return detail
        ? t("assistant-tasks.dispatch_reason_quota_detail", { ...base, detail })
        : t("assistant-tasks.dispatch_reason_quota", base);
    case "unavailable":
      return t("assistant-tasks.dispatch_reason_unavailable", base);
    case "kept":
      return t("assistant-tasks.dispatch_reason_kept", base);
    case "switched":
      return detail
        ? t("assistant-tasks.dispatch_reason_switched_detail", { ...base, detail })
        : t("assistant-tasks.dispatch_reason_switched", base);
    case "over_pace":
      return t("assistant-tasks.dispatch_reason_over_pace", base);
    default:
      return t("assistant-tasks.dispatch_reason_fallback", { ...base, reason: dispatch.reason });
  }
}

function PlanTaskRow({ n, task, numbered, numberClass, ultra, busy, onUltra }: { n: number; task: PlanTask; numbered: boolean; numberClass: string; ultra?: { on: boolean; blocked: string; usesDefault: boolean }; busy?: boolean; onUltra: (on: boolean) => void }) {
  const machines = useStore((s) => s.machines);
  const machine = machines.find((m) => m.id === task.machine)?.name ?? task.machine;
  // its launcher by the provider's display name, the startup ID in the chip's tooltip (#5029): the providers of the
  // assistant the chat belongs to, else the current one's
  const chatManager = useLinkManager();
  const chosen = useChosenManager();
  const launcherId = task.model ? undefined : task.launcher;
  // Plain Claude always uses its built-in title, so it doesn't need the hub's model configuration.
  const names = useProviderNames(chatManager ?? chosen ?? "", Boolean(launcherId && launcherId !== "claude"));
  const launcher = launcherId ? namedLauncher(launcherId, names) : null;
  const chips: { icon: IconName; text: string; title?: string }[] = [
    { icon: "machine", text: machine },
    { icon: "folder", text: task.cwd.split("/").filter(Boolean).at(-1) ?? task.cwd },
    // an explicit model wins over the preset's (resolved at the start, with the profile in use then); a launcher of its own
    // is said with it: a different one runs instead of the preset's
    { icon: "agent", text: task.model || [launcher && providerTitle(launcher), task.tier && t("assistant-tasks.preset", { tier: task.tier })].filter(Boolean).join(" · ") || t("assistant-tasks.default_model"), title: (launcher && providerIdNote(launcher)) || undefined },
  ];
  return (
    <div className={cx("flex flex-col gap-1.5", n > 1 && "border-t border-line pt-3")}>
      <div className="flex items-baseline gap-2 text-card-title font-semibold">
        {numbered && <span className={cx("flex size-[18px] shrink-0 items-center justify-center rounded-full bg-accent-tint", numberClass, "font-bold text-accent")}>{n}</span>}
        {task.title}
      </div>
      <div className="flex flex-wrap gap-1.5">
        {chips.map((c) => (
          <span key={c.icon} title={c.title} className="inline-flex h-6 items-center gap-1 rounded-full bg-field px-2 text-label text-ink-2">
            <Icon name={c.icon} size={12} />
            {c.text}
          </span>
        ))}
        <span className={cx("inline-flex h-6 items-center rounded-full px-2 text-label", task.readonly ? "bg-accent-tint text-accent" : "bg-field text-ink-2")}>
          {task.readonly ? t("assistant-tasks.readonly") : PERMISSION[task.permission || "default"] ?? task.permission}
        </span>
        {ultra && <UltracodeChip on={ultra.on} blocked={ultra.blocked} usesDefault={ultra.usesDefault} disabled={busy} onChange={onUltra} />}
      </div>
      {/* it is asked for where it can't run: say it starts without */}
      {ultra?.blocked && ultra.on && <div className="text-label text-orange">{t("ultracode.plan_blocked", { reason: ultra.blocked })}</div>}
      {task.why && <div className="text-label text-ink-2">{task.why}</div>}
      {(() => {
        const dispatchLine = planDispatchReason(task.dispatch);
        return dispatchLine ? <div data-testid="plan-task-dispatch" className="text-label text-ink-3">{dispatchLine}</div> : null;
      })()}
      {/* what the task will be held to, shown before "Start" confirms it (#3822) */}
      {task.brief && (
        <Suspense fallback={null}>
          <PlanBrief brief={task.brief} title={task.title} />
        </Suspense>
      )}
    </div>
  );
}
