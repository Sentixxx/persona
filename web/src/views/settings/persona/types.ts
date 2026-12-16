import type { api } from "../../../lib/api";
import type { AgentAutoNamingState } from "../AgentAutoNaming";
import type { CacheKeepaliveState } from "../CacheKeepaliveSettings";

export interface AssistantState extends AgentAutoNamingState, CacheKeepaliveState {
  manager?: string;
  default_permission_mode?: string;
  readonly_mode?: "sandbox" | "prompt";
  machine_id?: string;
  main?: string;
  main_machine_id?: string;
  main_mode?: string;
  main_front?: string;
  main_front_machine_id?: string;
  launcher?: string;
  cwd?: string;
  timezone?: string;
  notes?: string;
  notes_effective?: string;
  main_tasks_quiet?: boolean;
  approval_mirror_main?: boolean;
  approval_inline_preview?: boolean;
  approval_inline_preview_max_chars?: number;
  start_requested_tasks?: boolean;
  workspace_naming_version?: string;
  task_workspace_preference?: "prefer-existing" | "prefer-new";
  workspace_cleanup_retention?: string;
  main_background_folded?: boolean;
  fold_routine_relay_replies?: boolean;
  recent_task_chats?: boolean;
  agent_tasks?: boolean;
  close_ended_terminals?: boolean;
  inbox_signals?: boolean;
  inbox_todo_forward?: boolean;
  integrations_v2?: boolean;
  main_supervises_own_tasks?: boolean;
  auto_supervision_messages?: boolean;
  auto_supervision_mode?: string;
  supervision_triage?: boolean;
  delivery_gate?: string;
  /** Task orchestration policy: "guided" (default) or "model_led"; unset from a hub before it. */
  orchestration_policy?: string;
  /** Days a closed session stays listed before it archives itself: 0 is never, at most 3650. */
  archive_closed_days?: number;
  next_suggestions?: boolean;
  claude_interactive?: boolean;
  owner_reply_approval?: boolean;
  persistent_owner_action_cards?: boolean;
  owner_reply_approval_phrases?: string[];
  idle_close_hours?: number;
  memory_extension_standing_bytes?: number;
  memory_dreaming?: boolean;
  /** "Follow-up messages while replying": false = queue (default), true = send immediately; omitted on older hubs. */
  interject_background?: boolean;
}

export type ScopedApi = typeof api;

export type AgentsPatch =
  | { agent_tasks: boolean }
  | { close_ended_terminals: boolean }
  | { inbox_signals: boolean }
  | { inbox_todo_forward: boolean }
  | { main_supervises_own_tasks: boolean }
  | { archive_closed_days: number }
  | { idle_close_hours: number };

export const MAX_ARCHIVE_DAYS = 3650;
export const MAX_IDLE_HOURS = 8760;
export const STANDING_MEMORY_BYTES = [4096, 8192, 16384] as const;
export const DELIVERY_GATES = ["off", "merged", "live"] as const;
export const SUPERVISION_MODES = ["all", "outcomes", "off"] as const;
export const LEGACY_SUPERVISION_MODES = ["all", "off"] as const;

export function supervisionModeOf(
  info: Pick<AssistantState, "auto_supervision_mode" | "auto_supervision_messages"> | null | undefined,
): string | undefined {
  if (typeof info?.auto_supervision_mode === "string") return info.auto_supervision_mode;
  if (typeof info?.auto_supervision_messages === "boolean") return info.auto_supervision_messages ? "all" : "off";
  return undefined;
}
