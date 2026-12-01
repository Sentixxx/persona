Read this assistant's saved reference by id from repositories_list. Returns the canonical URL, saved details, verification_status and any verified_at or agent_check_url. An Agent's check is separate from provider verification. The user's explicit URL or path takes precedence. A reference is not authorization, so never infer a machine or checkout. This reads saved metadata only.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["id"],
  "properties": {
    "id": {"type": "string", "minLength": 1, "maxLength": 80, "description": "Stable saved binding id returned by this assistant's repositories_list, not a URL, machine, path or another assistant's id."}
  }
}
```
