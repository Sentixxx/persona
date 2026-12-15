Update an existing Persona project's name, description, scope, default pool, manager settings, or routing signals. Only provided fields are updated. Only available to the main assistant and active project leaders.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": [
    "id"
  ],
  "properties": {
    "id": {
      "type": "string",
      "minLength": 1,
      "maxLength": 128,
      "description": "ID of the existing project to update."
    },
    "name": {
      "type": "string",
      "minLength": 1,
      "maxLength": 80,
      "description": "Updated display name of the project."
    },
    "description": {
      "type": "string",
      "description": "Updated description."
    },
    "scope": {
      "type": "string",
      "description": "Updated scope."
    },
    "default_pool": {
      "type": "string",
      "description": "Updated default execution pool ID for work in this project."
    },
    "manager_settings": {
      "type": "object",
      "additionalProperties": false,
      "description": "Updated runtime settings for the project manager conversation.",
      "properties": {
        "pool_id": {
          "type": "string",
          "description": "Execution pool ID for the project manager (for example, neon)."
        },
        "machine_id": {
          "type": "string",
          "description": "Machine ID where the project manager runs."
        },
        "cwd": {
          "type": "string",
          "description": "Working directory (absolute path or ~/...) for the project manager."
        }
      }
    },
    "signals": {
      "type": "object",
      "additionalProperties": false,
      "description": "Updated routing signals for this project.",
      "properties": {
        "priority": {
          "type": "integer"
        },
        "folders": {
          "type": "array",
          "items": {
            "type": "object",
            "additionalProperties": false,
            "required": [
              "pattern"
            ],
            "properties": {
              "machine_id": {
                "type": "string"
              },
              "pattern": {
                "type": "string"
              }
            }
          }
        },
        "repos": {
          "type": "array",
          "items": {
            "type": "string"
          }
        },
        "external_refs": {
          "type": "array",
          "items": {
            "type": "string"
          }
        },
        "keywords": {
          "type": "array",
          "items": {
            "type": "string"
          }
        }
      }
    }
  }
}
```
