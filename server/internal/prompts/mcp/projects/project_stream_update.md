Update a direction (project stream) of a Persona project: rename it, change its description or position, or archive it (status "archived") and bring it back ("active"). Archiving keeps its Issues' filing; the board shows them as unfiled until they are filed again. Only provided fields change. Only available to the main assistant and active project leaders.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": [
    "project_id",
    "stream_id"
  ],
  "properties": {
    "project_id": {
      "type": "string",
      "minLength": 1,
      "description": "Project ID, name or manager direction ID."
    },
    "stream_id": {
      "type": "string",
      "minLength": 1,
      "description": "ID of the direction, from project_stream_list."
    },
    "name": {
      "type": "string",
      "minLength": 1,
      "maxLength": 80,
      "description": "New name."
    },
    "description": {
      "type": "string",
      "maxLength": 2000,
      "description": "New description."
    },
    "status": {
      "type": "string",
      "enum": [
        "active",
        "archived"
      ],
      "description": "archived hides the direction; active brings it back."
    },
    "sort_order": {
      "type": "integer",
      "description": "New display position."
    }
  }
}
```
