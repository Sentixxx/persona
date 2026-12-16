package rolecap

import (
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/defect"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
)

// ClassifyTool identifies the authority a tool requires. Unclassified tools require the outward domain.
func ClassifyTool(tool Tool) Domain {
	return opt.Fold(classifyTool(tool), func(domain Domain) Domain { return domain }, DomainOutward)
}

// HasClassification reports whether a tool matches a classification rule.
func (tool Tool) HasClassification() bool {
	return !classifyTool(tool).IsNone()
}

func classifyTool(tool Tool) opt.Option[Domain] {
	if tool == (Tool{}) {
		defect.Raise("rolecap.ClassifyTool", "the zero Tool")
	}
	switch tool.tool {
	case "a2a_get", "a2a_read", "a2a_sessions",
		"agent_read", "agents_list", "cloud_hosts",
		"conversation_read", "conversations_list", "decisions_query", "dispatch_read", "external_sources_read",
		"github_checks", "github_diff", "github_read", "github_search",
		"kb_agent_read", "kb_agent_search", "kb_folder_read", "kb_folder_search",
		"kb_get", "kb_history_status", "kb_list", "kb_search", "list_agents", "machines_list",
		"meeting_earlier", "meeting_lines", "project_list", "repositories_list", "repository_get",
		"resource_get", "resource_status", "rulebook_read", "search_knowledge", "show_event",
		"subscription_get", "subscription_list", "subscription_sources",
		"task_decisions", "task_gates", "task_get", "task_links",
		"todo_decisions", "todo_get", "todo_list", "todo_repositories_get", "view_get":
		return opt.Some(DomainObserve())
	case "conversation_archive", "conversation_rename", "conversation_tags_set", "conversation_unarchive",
		"decision_record", "direction_name", "meeting_highlights_set", "meeting_photo_note", "meeting_topics_set",
		"space_state_update", "task_create", "task_delete", "task_reopen", "task_scope", "task_update",
		"todo_bind_thread", "todo_complete", "todo_create", "todo_decision_add", "todo_delete", "todo_evidence_add",
		"todo_merge", "todo_reopen", "todo_repositories_set", "todo_repository_links_add", "todo_repository_links_set",
		"todo_split", "todo_update":
		return opt.Some(DomainIssueManage())
	case "external_sources_write", "launcher_import", "project_create", "project_update", "repository_add",
		"skill_import", "subscription_dry_run", "subscription_run", "subscription_save":
		return opt.Some(DomainProjectAdmin())
	case "a2a_cancel", "a2a_send", "agent_archive", "agent_autoname", "agent_autoname_receipt",
		"agent_interrupt", "agent_modes", "agent_send", "agent_start", "agent_supervise", "agent_switch",
		"agent_transfer", "agent_unarchive", "agents_switch", "ask_escalate", "conversation_new", "conversation_send",
		"conversations_switch", "delegate_task", "dispatch_start", "interaction_answer", "leader_task_plan",
		"leader_task_review", "meeting_delegate_task", "page", "resource_acquire", "resource_cancel", "resource_release",
		"resource_renew", "send_to_agent", "supervision_finish", "task_complete", "task_decided", "task_external_run",
		"task_plan", "task_plan_withdraw", "task_retry", "task_review", "task_spawn", "task_start_keys",
		"task_start_screen", "todo_external_run", "tree_allow_siblings", "tree_spawn", "view_show", "view_update":
		return opt.Some(DomainDispatch())
	case "browser_look", "cancel_followup", "computer_state", "connector_inbox_things", "delete_routine",
		"inbox_folders", "inbox_move", "inbox_replay", "kb_history_plan", "kb_history_resume", "kb_history_stop",
		"kb_update", "lark_image", "list_followups", "list_places", "model_probe", "model_profiles_list",
		"orca_bot_list", "orca_bot_read", "persona_settings", "save_place":
		return opt.Some(DomainPersonalIO())
	case "agent_communication", "bot_group_reply", "browser_fetch_download", "browser_run", "cloud_host_action", "computer_run", "file_transfer",
		"github_comment", "github_review", "inbox_draft", "inbox_post", "inbox_suggest", "iphone_do", "machine_redeploy",
		"mail_send", "message_send", "orca_bot_send", "owner_action_prepare", "secret_run", "todo_workspace", "urgent_call":
		return opt.Some(DomainOutward())
	case "a2a_report", "ask_persona", "ask_user", "ask_user_withdraw", "concern_report", "leader_progress",
		"notify_user", "report_to_supervisor", "tree_report":
		return opt.Some(DomainReport())
	}
	for _, prefix := range [...]string{
		"phone_", "mail_", "iphone_", "health_", "imessage_", "larkcli_", "schedule_", "model_profile_",
	} {
		if strings.HasPrefix(tool.tool, prefix) {
			return opt.Some(DomainPersonalIO())
		}
	}
	return opt.None[Domain]()
}
