Save a repository for this assistant with owner approval. The card shows its canonical URL, name and any Agent check. Returns repo_id, verification_status and evidence. Only provider success sets verified_at. If uncertain, read repositories_list before retrying. Undo in Settings > Repositories.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["url"],
  "properties": {
    "url": {"type": "string", "minLength": 1, "maxLength": 2048, "description": "Credential-free repository root or provider page."},
    "provider": {"type": "string", "enum": ["github", "gitlab"], "description": "Choose for a checked save on a self-hosted instance."},
    "save_mode": {"type": "string", "enum": ["reference"], "description": "Use for a requested offline HTTPS or Git SSH root. Omit to check with the provider."},
    "agent_check_url": {"type": "string", "maxLength": 2048, "description": "Credential-free HTTP(S) link to the Agent's own check."},
    "name": {"type": "string", "maxLength": 80},
    "aliases": {"type": "array", "maxItems": 10, "items": {"type": "string", "minLength": 1, "maxLength": 80}},
    "purpose": {"type": "string", "maxLength": 500}
  }
}
```
