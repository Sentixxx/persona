{{.Primary}}

{{if eq .Lang "ja"}}同じタイミングで予定されていた以下のルーティンも、この応答で実行してください。{{else if eq .Lang "zh-Hans"}}以下例行任务也在此时到期，请在同一轮中一并处理。{{else}}Handle these other routines due at the same time in this turn as well.{{end}}
{{range .Members}}
### {{.Title}}

{{.Prompt}}
{{end -}}
