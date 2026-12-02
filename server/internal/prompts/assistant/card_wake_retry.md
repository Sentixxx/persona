{{if eq .Language "zh-Hans"}}上一个回合没有处理这张卡片。请在本回合处理。{{if .OwnerAnswer}}先核对用户选定的操作是否已执行，再继续处理并告诉用户结果。{{else}}用 interaction_answer 回答；若需用户决定，用 ask_escalate，传入 {{if .TodoID}}todo_id={{.TodoID}}{{else}}此卡的 interaction_id{{end}}。{{end}}
{{else if eq .Language "ja"}}前のターンでこのカードが処理されませんでした。このターンで対応してください。{{if .OwnerAnswer}}ユーザーが選んだ操作が実行済みか確認してから対応し、結果をユーザーに伝えてください。{{else}}interaction_answer で回答してください。ユーザーの判断が必要なら、ask_escalate に{{if .TodoID}} todo_id={{.TodoID}} {{else}}このカードの interaction_id {{end}}を渡してください。{{end}}
{{else}}The previous turn left this card unhandled. Take action in this turn. {{if .OwnerAnswer}}Check whether the user's choice was already carried out before proceeding, and tell the user the result.{{else}}Answer with interaction_answer. If the user must decide, call ask_escalate with {{if .TodoID}}todo_id={{.TodoID}}{{else}}this card's interaction_id{{end}}.{{end}}
{{end}}
{{.Original}}
