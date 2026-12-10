// Task-local execution choices: computer and working directory. Models follow execution pools.
import { useState } from "react";
import { currentLanguage, t } from "../../i18n";
import { useChosenManager, useKnownDefault } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { taskExecutionNeedsOwnChat, type Task } from "../../lib/routines";
import { useStore } from "../../lib/store";
import { Button } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Field, inputClass } from "./parts";

export function TaskExecutionFields({ draft, saved, disabled, onChange }: { draft: Task; saved?: Task | null; disabled: boolean; onChange: (patch: Partial<Task>) => void }) {
  const machines = useStore((s) => s.machines);
  const picked = useChosenManager();
  const knownDefault = useKnownDefault();
  const manager = picked ?? knownDefault;
  const availableMachines = machines.filter((m) => !m.manager || m.manager === manager);
  const [expanded, setExpanded] = useState(false);
  const zh = currentLanguage() !== "en";
  const hasLegacyOverride = Boolean(draft.launcher || draft.model || draft.effort);
  const pickedMachine = availableMachines.find((m) => m.id === draft.execution_machine_id);
  const summaryParts = [
    pickedMachine?.name || draft.execution_machine_id || (zh ? "默认电脑" : "Default computer"),
    draft.cwd ? draft.cwd : null,
    hasLegacyOverride ? [draft.launcher, draft.model, draft.effort].filter(Boolean).join(" · ") : (zh ? "跟随能力池" : "Follow execution pool"),
  ].filter(Boolean);
  const summary = summaryParts.join(" · ");
  const incompatibleOrigin = taskExecutionNeedsOwnChat(draft, saved);

  return (
    <details onToggle={(e) => setExpanded(e.currentTarget.open)} className="rounded-card bg-inset p-3 shadow-hairline">
      <summary className="flex cursor-pointer list-none items-center gap-2 text-meta font-medium text-ink [&::-webkit-details-marker]:hidden">
        <Icon name="chevron" size={13} className={expanded ? "shrink-0" : "shrink-0 -rotate-90"} />
        <span className="shrink-0">{t("assistant-taskeditor.execution_options")}</span>
        <span className="min-w-0 flex-1 truncate text-label font-normal text-ink-2" title={summary}>{summary}</span>
      </summary>
      <div className="mt-3 flex flex-col gap-3">
        <p className="text-submeta leading-relaxed text-ink-3">
          {zh
            ? "例行任务自动跟随主对话的能力池与默认模型配置，无需单独配置旧启动器。"
            : "Routines automatically follow the main chat execution pool instead of per-task legacy launchers." /* i18n-ignore */}
        </p>
        <div className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-field px-3 py-2 text-label">
          <span className="text-ink-2">
            {hasLegacyOverride
              ? (zh ? `当前保留旧覆盖：${[draft.launcher, draft.model, draft.effort].filter(Boolean).join(" · ")}` : `Legacy override: ${[draft.launcher, draft.model, draft.effort].filter(Boolean).join(" · ")}`)
              : (zh ? "模型路由：跟随能力池" : "Model routing: follow execution pool")}
          </span>
          <div className="flex items-center gap-2">
            {hasLegacyOverride && (
              <Button
                size="sm"
                tone="quiet"
                disabled={disabled}
                onClick={() => onChange({ launcher: "", model: "", effort: "" })}
              >
                {zh ? "清除旧覆盖" : "Clear override" /* i18n-ignore */}
              </Button>
            )}
            <Button
              size="sm"
              tone="quiet"
              icon="layers"
              onClick={() => navigate("/pools")}
            >
              {zh ? "管理能力池" : "Manage pools" /* i18n-ignore */}
            </Button>
          </div>
        </div>
        <Field label={t("assistant-taskeditor.execution_computer")}>
          <select className={inputClass} value={draft.execution_machine_id ?? ""} disabled={disabled} onChange={(e) => onChange({ execution_machine_id: e.target.value })}>
            <option value="">{t("assistant-taskeditor.computer_default", { name: zh ? "主对话默认" : "Main default" })}</option>
            {draft.execution_machine_id && !availableMachines.some((m) => m.id === draft.execution_machine_id) && <option value={draft.execution_machine_id}>{draft.execution_machine_id}</option>}
            {availableMachines.map((m) => <option key={m.id} value={m.id}>{m.name}{m.online ? "" : ` · ${t("assistant-taskeditor.computer_offline")}`}</option>)}
          </select>
        </Field>
        <Field label={t("assistant-taskeditor.execution_directory")} note={t("assistant-taskeditor.directory_hint")}>
          <input className={inputClass} value={draft.cwd ?? ""} disabled={disabled} placeholder={t("assistant-taskeditor.directory_follow")} spellCheck={false} autoComplete="off" onChange={(e) => onChange({ cwd: e.target.value })} />
        </Field>
        <p className="text-submeta leading-relaxed text-ink-3">{t("assistant-taskeditor.execution_sessions")}</p>
        {incompatibleOrigin && <p role="alert" className="text-label text-red">{t("assistant-taskeditor.execution_own_chat")}</p>}
      </div>
    </details>
  );
}
