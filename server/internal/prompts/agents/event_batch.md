{{- if eq .Lang "en" -}}
{{- if eq (len .Events) 1}}1 new event{{else}}{{len .Events}} new events{{end}} from Persona, held while you were busy (not from the user; oldest first).{{if .More}} More are waiting and come in the next batch.{{end}}
{{- else if eq .Lang "ja" -}}
Persona からの新しいイベント {{len .Events}} 件です。作業中だったため保留していました（ユーザーの発言ではありません。古い順）。{{if .More}}残りは次のまとめで届きます。{{end}}
{{- else -}}
Persona 的 {{len .Events}} 条新事件，因你正忙而暂存（不是用户的话；按时间先后）。{{if .More}}其余的在下一批送达。{{end}}
{{- end}}
{{range .Events}}
[{{.ID}} · {{.Source}} · {{.At}}]
{{.Text}}
{{end -}}
