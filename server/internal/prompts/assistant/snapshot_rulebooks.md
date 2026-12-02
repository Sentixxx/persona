{{range $i, $b := .Books}}{{if $i}}
{{end}}{{if eq $.Language "日本語"}}- ルールブック {{.Slug}}（オーナーがこの方向のために会話の外で管理しているルール。書かれたとおりに従ってください）：{{range .Lines}}
  {{ctx .}}{{end}}{{if .Omitted}}
  （容量に収めるため、優先度の低いルール {{.Omitted}} 件を省略しました。必要なら rulebook_read で全文を読んでください）{{end}}{{else if $.Language}}- Rulebook {{.Slug}} (rules the owner maintains for this direction outside this conversation; follow them as written):{{range .Lines}}
  {{ctx .}}{{end}}{{if .Omitted}}
  ({{.Omitted}} lower-priority rules left out to fit; read the whole rulebook with rulebook_read when you need it){{end}}{{else}}- 规矩集 {{.Slug}}（主人在对话之外为这个方向维护的规矩，照着做）：{{range .Lines}}
  {{ctx .}}{{end}}{{if .Omitted}}
  （为控制篇幅省略了 {{.Omitted}} 条较低优先级的规矩，需要时用 rulebook_read 读全文）{{end}}{{end}}{{end}}
