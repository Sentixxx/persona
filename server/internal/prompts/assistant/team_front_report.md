{{- if eq .Language "zh-Hans" -}}
[执行层回传 route={{.Route}} status={{.Status}}{{if .Cut}} 已截断{{end}}]
{{- else if eq .Language "ja" -}}
[実行層からの報告 route={{.Route}} status={{.Status}}{{if .Cut}} 一部省略{{end}}]
{{- else -}}
[execution report route={{.Route}} status={{.Status}}{{if .Cut}} truncated{{end}}]
{{- end}}
<persona-context kind="execution_report">
{{.Text}}
{{- range .Links}}
{{.}}
{{- end}}
</persona-context>
