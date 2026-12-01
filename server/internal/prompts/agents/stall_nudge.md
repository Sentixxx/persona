{{- if eq .Lang "en" -}}
Persona check (not from the user): your session has shown no progress for about {{.Minutes}} minutes while it reads as working. If you are waiting on something, say what and until when; if you are stuck, say what blocks you and what you need; otherwise go on with the next step. If nothing changes, the user is told next.
{{- else if eq .Lang "ja" -}}
Persona からの確認です（ユーザーの発言ではありません）：作業中の表示のまま、約 {{.Minutes}} 分間進展が見られません。何かを待っているなら、何をいつまで待つのかを伝えてください。行き詰まっているなら、何が妨げで何が必要かを伝えてください。そうでなければ次の手順を進めてください。変化がなければ、次はユーザーに知らせます。
{{- else -}}
Persona 检查（不是用户的话）：你的会话显示在工作，但约 {{.Minutes}} 分钟没有进展。如果在等待什么，请说明在等什么、等到何时；如果卡住了，请说明卡在哪里、需要什么；否则请继续下一步。若仍无变化，接下来会通知用户。
{{- end -}}
