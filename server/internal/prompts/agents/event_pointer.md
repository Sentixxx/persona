{{- if eq .Lang "en" -}}… [truncated; full text: show_event {{.ID}}]
{{- else if eq .Lang "ja" -}}… [省略しました。全文: show_event {{.ID}}]
{{- else -}}… [已截断；全文：show_event {{.ID}}]
{{- end -}}
