# Forge CLI providers

Forge CLI providers are for Persona owners who already use a command-line tool to work with a code forge. Each configured provider appears as an Inbox source. Providers can also pass events to an Agent session that the owner selects.

## Set up a provider

Set `forge_cli_config` in the manager's `manager.json` to the path of a JSON file it can read. If the key is missing or empty, the manager loads no Forge CLI providers. The manager reads the file on startup. Restart the manager after changing it. Use a different provider ID for a different account or forge so that it gets its own poll history.

```json
{
  "forge_cli_config": "<path to providers.json>"
}
```

Install and sign in to the CLI on the computer running the manager, as the account that runs the manager. The list and CI log commands should use read-only access. The example uses placeholder commands. Adapt the argument arrays and JSON field paths to your CLI's actual interface.

```json
{
  "providers": [
    {
      "id": "example",
      "title": "Example Forge",
      "list_events": ["forge", "notifications", "--json"],
      "fetch_ci_log": ["forge", "ci-log", "--", "{thread}"],
      "post_comment": ["forge", "comment", "--", "{thread}", "{body}"],
      "timeout_seconds": 30,
      "max_concurrency": 2,
      "mapping": {
        "items": "$.items[*]",
        "id": ".id",
        "repo": ".repo.full_name",
        "author": ".author.login",
        "updated_at": ".updated_at",
        "url": ".url",
        "kind": ".kind",
        "thread": ".thread"
      },
      "auth_expired_patterns": ["login expired", "regex:HTTP 40[13]"],
      "self_logins": ["my-login"],
      "bot_logins": ["ci-service"],
      "mode": "notify"
    }
  ]
}
```

- `id` is a unique identifier of 1–32 lowercase letters or digits, starting with a letter. The connector ID in settings and the tool prefix are `forgecli` followed by the provider ID. Change `title` to rename the source while keeping its history.
- `list_events` must return one JSON value on stdout. The other two operations are optional. Each command is an array with the executable followed by its arguments. The CI log and comment commands require a standalone `{thread}` argument after a value-taking flag or the end-of-options separator `"--"`. Thread values that start with `-` are refused at runtime.
- Bind the comment body as `"--body={body}"` when the CLI supports that form, or pass `"{body}"` after the end-of-options separator `"--"`. Both forms keep a leading dash in the body from becoming a separate option. A legacy comment command with a separate body flag and value disables that comment operation and logs its JSON array index. The manager still loads the provider's other operations and the other providers.
- `mapping.items` selects the array with `$[*]` or a path such as `$.results.items[*]`. The other paths select fields relative to each item with dot-separated object keys. All eight paths are required. The ID can be a string or JSON number. The update time must be an RFC 3339 timestamp and the link must be an HTTP or HTTPS URL without embedded credentials. Use a stable thread identifier that is unique across all repositories on this provider, such as `team/project#12`.
- `timeout_seconds` is 1–120. `max_concurrency` is 1–16 and applies across all operations on that provider. Each program's stdout and stderr have separate 1 MiB limits. The manager must support Unix process groups.
- `auth_expired_patterns` contains case-sensitive substrings or Go regular expressions prefixed with `regex:`. The manager checks both stdout and stderr. An expired sign-in produces one Inbox notice per provider until a successful event poll clears the episode.
- `self_logins` and `bot_logins` match without regard to case. Logins ending in `[bot]` are also ignored. The three lists may be omitted.

Unknown and duplicate fields and invalid values are reported by JSON path in the manager log. Those validation errors reject the file.

## Choose how events are handled

| Mode | What happens after a new event |
| --- | --- |
| `notify` | Persona adds a For your information item to the Inbox. |
| `advise` | Persona adds a Needs you item with a read-only investigation request. The Inbox AI twin uses that request to propose options when the twin is enabled and the owner's Inbox policies allow it. |
| `agent` | Persona sends the event to the session subscribed to its exact thread. A thread with no subscription uses `advise` instead. A temporarily unavailable subscribed session keeps its events queued for retry. |

To subscribe a session, add `session_subscriptions` to the provider. Supply the existing machine and session IDs shown in Agents. An entry applies to one exact mapped thread on this provider. If you remove or change a subscription, Persona moves queued events to the Inbox when it knows they never reached the previous session.

```json
"session_subscriptions": [
  {"thread": "team/project#12", "machine_id": "<machine id>", "session_id": "<session id>"}
]
```

The first successful poll records the newest timestamp and the IDs seen at that timestamp. Persona then checks once a minute and accepts unseen IDs at the saved timestamp as well as newer events. Use a list command that includes the saved timestamp and returns all later events, with enough coverage to survive expected downtime. The watermark, deduplication keys, recent Inbox entries and pending deliveries live in the manager's database. The source retains up to 2,000 recent Inbox entries for seven days.

When a batch fills the session-delivery queue, Persona saves the events that fit, drains the queue, and resumes admission at the first event that did not fit. New deliveries use a receipt scoped to the manager, provider, machine and session. Retries reuse the saved receipt. For events queued with the older receipt format, the hub checks the recorded machine and session. A matching destination keeps its existing delivery state, including when the old machine ID has become an alias. If another destination claimed the receipt, Persona saves a new scoped receipt before trying delivery.

If the hub reports that a delivery might have gone through, Persona logs the receipt and sets the event aside in the manager's database. Later events for that session can still be delivered. Changing a subscription also sets aside events from earlier attempts whose outcome is still uncertain. Losing the hub connection before a request goes out, or having the hub refuse the attempt because the subscribed computer was removed, leaves the earlier delivery evidence intact. The source keeps up to 2,000 uncertain records for seven days, pruning them after a successful poll.

## Command and approval boundaries

The manager runs the configured executable with separate arguments. It ends the process group after each command, including on success, cancellation, and time or output limits. Only use commands you trust to run as the manager account. Check that your CLI honors the configured flag binding or end-of-options separator. Keep credentials in the CLI's login store and exclude secrets from command output.

The provider has no merge operation. Posting a comment requires the owner's confirmation card for the exact thread and text every time, including when a connector rule would otherwise allow it. The Inbox row opens the forge link. Ask Persona to post through the configured provider when you want a comment sent.
