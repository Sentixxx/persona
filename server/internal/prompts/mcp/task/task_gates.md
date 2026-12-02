{{if eq .Lang "ja"}}タスクの開始条件を確認・変更します。add には kind と target（先行タスク ID、PR の URL、または手動確認の識別子）が必要です。satisfy と remove には gate_id が必要です。本人が確認した手動条件だけを satisfy で解除してください。{{else if eq .Lang "en"}}List or change a task's start gates. For add, supply kind and target (prerequisite task ID, PR URL or manual check reference). For satisfy and remove, supply gate_id. Only a manual wait can be satisfied directly. Use satisfy when the person confirms that check.{{else}}查看或修改任务的启动门禁。add 需要 kind 和 target（前置任务 ID、PR URL 或人工检查标识）；satisfy 和 remove 需要 gate_id。仅可在用户确认后用 satisfy 解除人工门禁。{{end}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["id", "action"],
  "properties": {
    "id": {"type": "string"},
    "action": {"type": "string", "enum": ["list", "add", "satisfy", "remove"]},
    "kind": {"type": "string", "enum": ["todo_done", "pr_merged", "manual_wait"]},
    "target": {"type": "string"},
    "condition": {"type": "object"},
    "gate_id": {"type": "string"}
  }
}
```
