List Persona projects and their managers, execution pools, and routing signals. Only available to the main assistant and active project leaders.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "include_retired": {
      "type": "boolean",
      "description": "Include archived or merged projects. Defaults to false."
    }
  }
}
```
