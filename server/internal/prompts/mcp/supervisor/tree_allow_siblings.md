{{if eq .Lang "ja"}}直属の子セッションが閲覧・連絡できる兄弟セッションの一覧を置き換えます。空の一覧を渡すと許可をすべて解除します。{{else if eq .Lang "en"}}Replace the sibling sessions a direct child may read and message. Pass an empty list to clear the permissions.{{else}}替换直属子会话可以读取和联系的同级会话列表。传入空列表可清除权限。{{end}}

```json
{
  "type": "object",
  "required": ["session_id", "siblings"],
  "properties": {
    "machine_id": {"type": "string"},
    "session_id": {"type": "string"},
    "siblings": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["machine_id", "session_id"],
        "properties": {
          "machine_id": {"type": "string"},
          "session_id": {"type": "string"}
        }
      }
    }
  }
}
```
