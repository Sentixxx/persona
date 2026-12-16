{{- if eq .Language "zh-Hans" -}}
[用户回答了你的问题] {{.Question}}
{{- else if eq .Language "ja" -}}
[ユーザーが質問に答えました] {{.Question}}
{{- else -}}
[the owner answered your question] {{.Question}}
{{- end}}
<persona-context kind="owner_answer">
{{.Answer}}
</persona-context>
