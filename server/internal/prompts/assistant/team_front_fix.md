{{- if eq .Language "zh-Hans" -}}
你上一条回答末尾的 <persona-control> 指令块无效，没有执行任何指令。问题：
{{- else if eq .Language "ja" -}}
直前の回答の末尾にある <persona-control> 指令ブロックが無効だったため、指令は実行していません。問題：
{{- else -}}
The <persona-control> block at the end of your last answer was invalid, so no directive was carried out. Problems:
{{- end}}
{{- range .Problems}}
- {{.}}
{{- end}}
{{if eq .Language "zh-Hans" -}}
只输出一个修正后的指令块 <persona-control>{"v":1,"directives":[...]}</persona-control>，不要写正文。不需要指令时输出 <persona-control>{"v":1,"directives":[]}</persona-control>。
{{- else if eq .Language "ja" -}}
修正した指令ブロック <persona-control>{"v":1,"directives":[...]}</persona-control> だけを出力し、本文は書かないでください。指令が不要なら <persona-control>{"v":1,"directives":[]}</persona-control> を出力してください。
{{- else -}}
Answer with only the corrected block <persona-control>{"v":1,"directives":[...]}</persona-control> and no reply text. When no directive is needed, answer <persona-control>{"v":1,"directives":[]}</persona-control>.
{{- end}}
