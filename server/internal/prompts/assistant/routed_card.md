{{if .Supervisory}}Card ({{.Source}}) routed to you for a decision.{{else if eq .Language "zh-Hans"}}请审核这张内部卡片（{{.Source}}）。{{else if eq .Language "ja"}}この内部カード（{{.Source}}）を審査してください。{{else}}Non-owner card ({{.Source}}) routed to you for a decision.{{end}}
interaction_id={{.InteractionID}} kind={{.Kind}}{{with .Machine}} machine={{.}}{{end}}{{with .SessionID}} session_id={{.}}{{end}}{{with .Tool}} tool={{.}}{{end}}
{{- if .ConfirmOutbound}}
{{if eq .Language "zh-Hans"}}请核实发起请求的对话是否已获授权向其负责的目标 Agent 委派任务。为保护隐私，消息正文不对审核方显示。{{else if eq .Language "ja"}}発信元の会話に、担当する対象Agentへ作業を委任する権限があるか確認してください。プライバシー保護のため、メッセージ本文は伏せられています。{{else}}Review whether the caller is authorized to delegate to the owned target Agent. The message content is withheld for privacy.{{end}}
{{- with .Target}}
{{- if and .Machine .SessionID}}
{{if eq $.Language "zh-Hans"}}目标 Agent{{else if eq $.Language "ja"}}対象Agent{{else}}Target Agent{{end}} machine={{printf "%q" .Machine}} session_id={{printf "%q" .SessionID}}
{{- end}}
{{- if .TodoID}}
{{if eq $.Language "zh-Hans"}}进行中的待办{{else if eq $.Language "ja"}}進行中のTo-do{{else}}Open to-do{{end}} todo_id={{printf "%q" .TodoID}} caller_owns_or_supervises={{.CallerOwnsOrSupervises}} main_owns_or_supervises={{.MainOwnsOrSupervises}}
{{- else}}
{{if eq $.Language "zh-Hans"}}尚未核实进行中的待办授权。{{else if eq $.Language "ja"}}進行中のTo-doによる委任権限は確認できていません。{{else}}Open to-do authorization could not be verified.{{end}}
{{- end}}
{{- end}}
{{- else if .Ask}}
{{.Ask}}
{{- end}}
{{- if .EscalationReason}}
{{if eq .Language "zh-Hans"}}下级主管升级说明{{with .EscalatedBy}}（来自 {{.}}）{{end}}：{{.EscalationReason}}{{with .EscalationRecommend}}；推荐：{{.}}{{end}}{{with .EscalationWhyOwner}}（why_owner={{.}}）{{end}}。如你能直接决策请调用 interaction_answer；如确需主人拍板请调用 ask_escalate。{{else if eq .Language "ja"}}下位リーダーからのエスカレーション{{with .EscalatedBy}}（{{.}}）{{end}}: {{.EscalationReason}}{{with .EscalationRecommend}} / 推奨: {{.}}{{end}}{{with .EscalationWhyOwner}} (why_owner={{.}}){{end}}。判断できる場合は interaction_answer、オーナー確認が必要な場合は ask_escalate を呼んでください。{{else}}Escalated by subordinate supervisor{{with .EscalatedBy}} ({{.}}){{end}}: {{.EscalationReason}}{{with .EscalationRecommend}}; recommendation: {{.}}{{end}}{{with .EscalationWhyOwner}} (why_owner={{.}}){{end}}. Decide with interaction_answer if you can handle it, or call ask_escalate if the owner must decide.{{end}}
{{- end}}
{{- if .Answer}}

{{if eq .Language "zh-Hans"}}调用 interaction_answer，使用下方卡片发起方的 machine 和 session_id，并在 reason 中简要说明理由。{{if .Approval}}allow 为 true 表示允许，为 false 表示拒绝。{{else}}在 answers 中将每个问题映射到选中的选项。{{end}}仅用文字回复会让卡片继续等待。
{{else if eq .Language "ja"}}以下のカード発信元の machine と session_id で interaction_answer を呼び出し、reason に理由を簡潔に記入してください。{{if .Approval}}allow は承認なら true、拒否なら false です。{{else}}answers には質問ごとに選んだ選択肢を指定してください。{{end}}テキストだけの返信ではカードは保留のままです。
{{else}}Call interaction_answer using the card origin's machine and session_id below, and give a brief reason. {{if .Approval}}Set allow to true to approve or false to deny.{{else}}Use answers to map each question to its chosen option.{{end}} A plain-text reply leaves the card pending.
{{end -}}
{"interaction_id":{{printf "%q" .InteractionID}},"machine":{{printf "%q" .Machine}},"session_id":{{printf "%q" .SessionID}},{{if .Approval}}"allow":true{{else}}"answers":{"<question>":"<option>"}{{end}},"reason":"<reason>"}
{{- end}}
