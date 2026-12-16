{{- if eq .Language "zh-Hans" -}}
<persona-context kind="context" title="来自 Persona 前台" url="">
这条消息来自 Persona 前台：用户在团队模式下跟前台对话，前台把下面这件事交给你办。用你平时的工具和流程去做（需要时照常用 task_plan 派任务、建待办、问用户）。这一回合最后一条回复会被自动压缩回传给前台，由前台转告用户：把结论、需要用户做的事和相关链接写在最后一条回复里。不要用 conversation_send 回复前台。
{{- if .Intent}}
意图：{{.Intent}}{{if .Readonly}}（只读，不要修改任何东西）{{end}}{{if .Workspace}}；工作区：{{.Workspace}}{{end}}
{{- end}}
{{- if .TodoID}}
相关待办：{{.TodoID}}
{{- end}}
</persona-context>
{{- else if eq .Language "ja" -}}
<persona-context kind="context" title="Persona 窓口から" url="">
このメッセージは Persona 窓口からです。ユーザーはチームモードで窓口と話していて、窓口が次の仕事をあなたに任せました。いつものツールと手順で進めてください（必要なら通常どおり task_plan での依頼、ToDo の作成、ユーザーへの質問を行います）。このターンの最後の返答は自動的に要約されて窓口に届き、窓口がユーザーに伝えます。結論、ユーザーがすべきこと、関連リンクを最後の返答に書いてください。conversation_send で窓口に返信しないでください。
{{- if .Intent}}
意図：{{.Intent}}{{if .Readonly}}（読み取り専用、何も変更しないでください）{{end}}{{if .Workspace}}、ワークスペース：{{.Workspace}}{{end}}
{{- end}}
{{- if .TodoID}}
関連する ToDo：{{.TodoID}}
{{- end}}
</persona-context>
{{- else -}}
<persona-context kind="context" title="From the Persona front" url="">
This message comes from the Persona front: the owner is talking with the front in team mode, and it hands you the work below. Do it with your usual tools and workflow (task_plan, to-dos and questions to the owner as you normally would). The last reply of this turn is summarized back to the front automatically, and the front tells the owner: put the outcome, anything the owner must do and the relevant links in that last reply. Do not answer the front with conversation_send.
{{- if .Intent}}
Intent: {{.Intent}}{{if .Readonly}} (read only: change nothing){{end}}{{if .Workspace}}; workspace: {{.Workspace}}{{end}}
{{- end}}
{{- if .TodoID}}
Related to-do: {{.TodoID}}
{{- end}}
</persona-context>
{{- end}}
{{.Brief}}
