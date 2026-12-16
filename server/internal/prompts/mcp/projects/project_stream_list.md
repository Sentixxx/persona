List a Persona project's directions (project streams): the topic groups inside one project that its Issues are filed under. These are not leader conversations. With include_issues, answer the project board instead: each direction with its Issues, plus the unfiled group, each Issue with its state (intake, in_progress, needs_user or done), a one-line progress summary and its active Agents. Only available to the main assistant and active project leaders.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": [
    "project_id"
  ],
  "properties": {
    "project_id": {
      "type": "string",
      "minLength": 1,
      "description": "Project ID, name or manager direction ID."
    },
    "include_archived": {
      "type": "boolean",
      "description": "Include archived directions. Defaults to false."
    },
    "include_issues": {
      "type": "boolean",
      "description": "Answer the project board with each direction's Issues. Defaults to false."
    }
  }
}
```
