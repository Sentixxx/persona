{{if eq .Lang "ja"}}依頼されたタスクを再開します。担当者や作業履歴がある場合は本人の確認が必要なことがあります。{{else if eq .Lang "en"}}Reopen a task at the person's request. Linked work can require confirmation.{{else}}按用户要求重新打开任务。已有执行记录时可能需要确认。{{end}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["id"],
  "properties": {
    "id": {"type": "string"}
  }
}
```
