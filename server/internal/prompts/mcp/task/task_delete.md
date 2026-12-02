{{if eq .Lang "ja"}}依頼されたタスクの削除を提案します。削除前に本人が確認します。{{else if eq .Lang "en"}}Propose deleting the requested task. The person confirms before it is deleted.{{else}}提出删除用户指定的任务。删除前须由用户确认。{{end}}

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
