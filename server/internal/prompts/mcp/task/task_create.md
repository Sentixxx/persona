{{if eq .Lang "ja"}}単独のタスクを記録します。実行を依頼する場合は、返された ID を task_plan の todo_id に指定します。{{else if eq .Lang "en"}}Record one flat task. To propose execution, pass its ID in task_plan's todo_id.{{else}}记录一条独立任务。需要执行时，将返回的 ID 填入 task_plan 的 todo_id。{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["title"],
  "properties": {
    "title": {"type": "string"},
    "notes": {"type": "string"}
  }
}
```
