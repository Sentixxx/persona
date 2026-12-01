Read the owner's managed rulebooks (read-only). No rulebook: lists them when there is more than one. format markdown (default): the active rules as the rulebook renders them; entries: the entries themselves. group, query (words in text or key), review_due (only rules due for review), include_history (superseded, expired and wrong ones too), entry_id (one entry).{{template "shared/mcp_language" .}}

```json
{"type":"object","properties":{"rulebook":{"type":"string"},"format":{"type":"string","enum":["markdown","entries"]},"group":{"type":"string"},"query":{"type":"string"},"include_history":{"type":"boolean"},"entry_id":{"type":"string"},"review_due":{"type":"boolean"}},"additionalProperties":false}
```
