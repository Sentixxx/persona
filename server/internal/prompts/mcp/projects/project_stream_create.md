Create a direction (project stream) inside a Persona project: a topic group its manager files Issues under, such as "Sidebar experience" or "Permissions". An active direction's name is unique in its project. File an Issue under it with todo_update's project_stream_id. Only available to the main assistant and active project leaders.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": [
    "project_id",
    "name"
  ],
  "properties": {
    "project_id": {
      "type": "string",
      "minLength": 1,
      "description": "Project ID, name or manager direction ID."
    },
    "name": {
      "type": "string",
      "minLength": 1,
      "maxLength": 80,
      "description": "Short name of the direction."
    },
    "description": {
      "type": "string",
      "maxLength": 2000,
      "description": "What belongs in this direction."
    },
    "sort_order": {
      "type": "integer",
      "description": "Display position; omit to put it last."
    }
  }
}
```
