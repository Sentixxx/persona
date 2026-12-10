{{- if eq .Language "zh-Hans" -}}
[事项 {{.ID}} · 项目 {{.Project}}]
标题：{{.Title}}
{{if .Notes}}
说明：
{{.Notes}}
{{end}}{{if .Criteria}}
验收条件：
{{range .Criteria}}- {{.}}
{{end}}{{end}}{{if .Instruction}}
补充说明：
{{.Instruction}}
{{end}}
{{if .Master}}请协调处理此事项。需要用户决定时请说明问题，准备就绪后请提交审核。{{else}}请处理此事项，准备就绪后总结改动和验证结果。{{end}}
{{- else if eq .Language "ja" -}}
[課題 {{.ID}} · プロジェクト {{.Project}}]
件名：{{.Title}}
{{if .Notes}}
説明：
{{.Notes}}
{{end}}{{if .Criteria}}
受け入れ条件：
{{range .Criteria}}- {{.}}
{{end}}{{end}}{{if .Instruction}}
追加の指示：
{{.Instruction}}
{{end}}
{{if .Master}}この課題の進行を調整してください。判断が必要なときはユーザーに伝え、準備ができたらレビューを依頼してください。{{else}}この課題に取り組み、準備ができたら変更点と確認結果をまとめてください。{{end}}
{{- else -}}
[Issue {{.ID}} · Project {{.Project}}]
Title: {{.Title}}
{{if .Notes}}
Description:
{{.Notes}}
{{end}}{{if .Criteria}}
Acceptance criteria:
{{range .Criteria}}- {{.}}
{{end}}{{end}}{{if .Instruction}}
Additional instructions:
{{.Instruction}}
{{end}}
{{if .Master}}Coordinate this Issue. Report when it is ready for review or when a user decision is needed.{{else}}Work on this Issue and summarize the changes and verification when it is ready for review.{{end}}
{{- end -}}
