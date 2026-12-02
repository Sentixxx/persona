{{if eq .Lang "ja"}}タスクのタイトル、メモ、通知設定を更新します。指定した項目だけが変わります。{{else if eq .Lang "en"}}Edit a task's title, notes or quiet setting. Only supplied fields change.{{else}}修改任务的标题、备注或静默设置。仅更新提供的字段。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["id"],
  "properties": {
    "id": {"type": "string"},
    "title": {"type": "string"},
    "notes": {"type": "string"},
    "quiet": {"type": "boolean"}
  }
}
```
