Search this assistant's saved names, aliases, paths and purposes to resolve repository identity. Use repository_get for details. The user's explicit URL or path takes precedence. Results include verification_status and any agent_check_url. An Agent's check is separate from provider verification. References grant no access and identify no machine or checkout. Non-repository tasks need no lookup.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "query": {"type": "string", "maxLength": 200, "description": "Optional case-insensitive substring of a saved name, alias, full path or purpose; omit to browse. Preserve explicit user repository choices."},
    "cursor": {"type": "string", "maxLength": 1024, "description": "Opaque next_cursor from this assistant's previous page with the same query. Restart without it if the saved references changed."},
    "limit": {"type": "integer", "minimum": 1, "maximum": 50, "description": "Results per page, default 20; at most 50."}
  }
}
```
