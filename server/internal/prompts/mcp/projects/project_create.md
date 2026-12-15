Create a Persona project, register its project leader (manager), sync project roles, and start the manager on the requested execution pool (for example, pool_id "neon"). Only available to the main assistant and active project leaders.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": [
    "name"
  ],
  "properties": {
    "name": {
      "type": "string",
      "minLength": 1,
      "maxLength": 80,
      "description": "Display name of the project."
    },
    "id": {
      "type": "string",
      "maxLength": 128,
      "description": "Optional URL-safe project slug (lowercase letters, digits, dashes, underscores). Derived from name when omitted."
    },
    "description": {
      "type": "string",
      "description": "Short summary of what the project covers."
    },
    "scope": {
      "type": "string",
      "description": "Boundaries and responsibilities of the project."
    },
    "default_pool": {
      "type": "string",
      "description": "Default execution pool ID for work routed to this project."
    },
    "manager_settings": {
      "type": "object",
      "additionalProperties": false,
      "description": "Optional runtime settings for the project manager conversation.",
      "properties": {
        "pool_id": {
          "type": "string",
          "description": "Execution pool ID for the project manager (for example, neon)."
        },
        "machine_id": {
          "type": "string",
          "description": "Optional machine ID where the project manager runs."
        },
        "cwd": {
          "type": "string",
          "description": "Optional working directory (absolute path or ~/...) for the project manager."
        }
      }
    },
    "signals": {
      "type": "object",
      "additionalProperties": false,
      "description": "Optional routing signals used to sort sessions and items into this project.",
      "properties": {
        "priority": {
          "type": "integer",
          "description": "Routing signal priority."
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
