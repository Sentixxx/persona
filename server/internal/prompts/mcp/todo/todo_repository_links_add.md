Add 1–50 issue/PR URLs. role: delivery (default) or reference (research, dedup, upstream); links[].role overrides role. Auto-group, deduplicate and preserve metadata. Nonempty titles refresh; omitted/empty keep. Explicit adds restore removals. Replace/remove with set tools. Associations never prove completion.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "id"
  ],
  "properties": {
    "id": {
      "type": "string"
    },
    "role": {
      "type": "string",
      "enum": [
        "delivery",
        "reference"
      ]
    },
    "urls": {
      "type": "array",
      "minItems": 1,
      "maxItems": 50,
      "items": {
        "type": "string"
      }
    },
    "links": {
      "type": "array",
      "maxItems": 50,
      "items": {
        "type": "object",
        "required": [
          "url"
        ],
        "properties": {
          "url": {
            "type": "string"
          },
          "title": {
            "type": "string",
            "description": "Plain source title; trim; ≤1024 UTF-8 bytes.",
            "maxLength": 1024
          },
          "role": {
            "type": "string",
            "enum": [
              "delivery",
              "reference"
            ]
          }
        },
        "additionalProperties": false
      }
    }
  },
  "additionalProperties": false
}
```
