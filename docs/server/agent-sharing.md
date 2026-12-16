# Agent and Assistant conversation sharing

The owner publishes a selection of sanitized messages. The manager seals that
selection and serves it through a read-only link. Anyone with the link can read
the publication until it expires or the owner revokes it. The link grants no
access to the terminal, original transcript, or account.

## Deployment and transport

Public sharing is off by default. The center hub checks these sources in order.

1. `sharing.public_origin` in the hub configuration takes precedence and locks
   the setting in the app. An invalid configured value disables sharing.
2. The hub can use the `sharing_site` address saved in Settings.
   `GET /api/v1/sharing/site` reports the source, readiness and editing permission.
   Only a live full-role device enrolled under the hub's sole owner can save
   `{"origin":"https://share.example.test"}` with `PUT /api/v1/sharing/site`.
   An empty origin clears the saved value. Writes serialize and recheck ownership.
   The hub ties this choice to the original owner, device and binding revision.
   Adding a second owner or retiring the saving device invalidates the choice.
   Older settings without this identity need confirmation again. The hub checks
   sole ownership when issuing or copying a link and rejects links returned by
   a manager with an outdated address.
3. With `sharing.use_public_url` explicitly enabled, the hub can use its
   configured public `public_url`. Otherwise a suggested address remains a
   suggestion until the owner saves it.

Use an HTTP or HTTPS origin without user information, path, query or fragment.
Prefer HTTPS on a dedicated sharing domain. Private-network-only mode, loopback, private IP addresses and
local-only hostnames are ineligible. A request Host or forwarded header cannot
enable sharing. The operator must route the chosen origin to the hub and verify
its public reachability. No setting opens a listener.

The web distribution must include `public-share/index.html` and its independent
`share-assets/` graph. Without the viewer or a valid public address, public
reads and new links are unavailable. On a dedicated sharing host, only the
viewer, its assets, favicons and the exact read API are served. Other paths
return 404. On the hub's own origin, those sharing paths use the same anonymous
handler while other requests keep the application's normal access checks.
Assistant sharing also requires `sharing.assistant`, which defaults to false.

### Independent HTTP ingress

For an unprivileged separate port without changing the hub's socket-activation
configuration, run the standalone public-only ingress from the installed binary:

```sh
personad share-http --listen :18081 \
  --upstream http://127.0.0.1:18080 \
  --public-origin http://share.example.test:18081 \
  --hub-config <private hub configuration>
```

Choose unused ports from the deployment's own configuration, not these examples.
Set `sharing.public_origin` to the same public origin. The hub loads it at startup;
`admin/reload` does not update sharing. When an existing automatic release process
is in use, wait for its normal release and verify the serving configuration before
starting the ingress. Do not restart, switch or redeploy the hub solely to open the
sharing port without separate authorization. A URL change by itself is not proof
that the running process has loaded it.

This command starts no hub, manager, runtime or database. It accepts only an
explicit HTTP origin with an unprivileged port and a literal-loopback HTTP upstream.
It rejects unexpected Host, nonpublic/encoded/absolute paths, bodies, upgrades and
non-GET methods before contacting the hub. The upstream Host is fixed to the
sharing authority, client credentials and forwarded headers are removed, and
upstream cookies, redirects, login challenges and compressed/oversized bodies fail
closed. Every response has the restrictive sharing headers; request paths and
capabilities are never logged. Only the viewer, isolated `.js`/`.css` assets and
exact anonymous capability API are eligible.

The ingress bounds accepted connections (64), simultaneous relays (16), request
and response headers (16 KiB), upstream requests (10 seconds) and fully buffered
responses (1 MiB). The upstream retains its own capability and token/IP limits.
The private Unix-owned mode0600 configuration must also contain
`sharing.ingress_key`: 32 independently random bytes encoded as 64 hexadecimal
characters, never copied into command arguments, URLs, logs or client state.
Configure the key and origin before the hub's normal configuration lifecycle;
this ingress reads the existing file without starting another hub.

The ingress MAC binds its actual TCP peer IP, timestamp and exact GET authority,
path and query. Only the exact anonymous capability API arriving on literal
loopback verifies that proof, within 30 seconds, and uses its canonical IP for the
existing IPv4 / IPv6 /64 budget. The key grants no account, management or content
access; the publication capability and ownership checks remain mandatory. Client
forwarding/proof headers are removed before the ingress creates its own proof.
No general X-Forwarded-For or proxy-protocol trust is enabled. The original direct
public ingress still budgets its actual peer when no authenticated proof exists.

Before opening its listener, the command makes one bounded anonymous probe and
requires the hub's proof acknowledgement. A legacy, unconfigured or wrongly keyed
upstream cannot open the sharing listener. Losing acknowledgement on an API
response blocks subsequent anonymous relays until the separate ingress service is
started again after verification; it never falls back to one shared loopback
budget. The acknowledgement and proof are never returned to readers. This
restores IP isolation, not a guarantee against distributed load; all resource and
per-token bounds remain in force.

Run it under a separate user service for persistence. Stopping that service
closes only the sharing port. A change to the configured origin requires the
hub's normal configuration lifecycle. A saved site change takes effect online.
Changing hosts does not revoke tokens. Distribute a fresh copy of the URL
after an address change and revoke the publication to invalidate all copies.

HTTP sends the bearer link and selected content in clear text. Catalogs and
previews expose `requires_insecure_transport_ack` and a localized warning on
HTTP. Creating or widening a share over HTTP always requires
`acknowledgement.insecure_transport` set to true.

All sharing responses, errors included, use no-store, nosniff, no-referrer,
noindex/noarchive, a strict self-only script/style/connect CSP, no workers, no
framing, no form submission, and same-origin resource policy. The CSP includes
`frame-ancestors 'none'`. The sharing relay allowlists response headers and
strips app cookies, bearer credentials, manager selectors and operation receipts
before forwarding public reads. The manager cannot set cookies or redirect the
viewer. The token in a link can persist in browser history and reverse proxy
logs even with `Referrer-Policy: no-referrer`. Use a dedicated domain to isolate
sharing traffic and mask both capability-bearing paths in proxy and access logs.
Application logs mask them and suppress sharing panic payloads.

## Trusted ownership

Owner identity is the pair of enrolling authority and random subject UUID, not a
device name, GitHub login, native role, session creator label, or first share.
The closed administrative API requires its existing persisted administrator
session, access scope, JSON write checks and `X-Persona-CSRF` protection.

| Administrative request | JSON fields / result |
| --- | --- |
| `GET /api/v1/admin/owner-subjects` | `{subjects:[{owner_subject,label,revision}]}` |
| `POST /api/v1/admin/owner-subjects` | `{label,reason}` → 201 `{owner_subject,revision,label}` |
| `GET /api/v1/admin/devices/{credential_id}/owner` | `{credential_id,owner_subject:null or UUID,binding_revision,revoked}` |
| `PUT /api/v1/admin/devices/{credential_id}/owner` | `{owner_subject,expected_revision,reason}` → binding |
| `DELETE /api/v1/admin/devices/{credential_id}/owner` | `{expected_revision,reason}` → retired binding; credential revoked atomically |
| `GET /api/v1/admin/sessions/{mid}/{sid}/ownership-inspection` | `{verification_id,verification_version,incarnation,owner_subject,owner_revision,source_kind,complete,message_count,preview,expires_at}` |
| `POST /api/v1/admin/sessions/{mid}/{sid}/owner` | `{verification_id,verification_version,owner_subject,expected_owner_revision:0,confirmed:true,reason}` → `{owner_subject,owner_revision,incarnation,audit_id}` |

Only an existing, live, ordinary full-role device credential may be enrolled.
Master, pairing, answer-only, Link, peer and extension credentials cannot enroll.
Initial binding revision is zero. Reassignment is not supported; identical
confirmation is an audited no-op. Withdrawal retains the binding and advances its
revision. Every existing SQL credential-revocation path retires its binding.
Replacement during token exchange never inherits the replaced credential's subject.
Multiple explicitly enrolled credentials can share a subject; revoking one does
not revoke the subject's publications or the other credentials.

On a hub with exactly one owner, that owner can claim any eligible unassigned
non-Assistant session, including one started outside their devices. This grants
access to the session's shareable history. An enrolled device can inspect the
claim with `GET /api/v1/sessions/{mid}/{sid}/ownership-claim`. Only an explicit
POST to the same path with `confirmed` set to true can claim it. The device can
send the inspection ID and version together, or request fresh verification
at confirmation without a preview. Both paths check the current source and
ownership. Confirming a claim publishes no content. A
delegated candidate can only confirm their own claim. Viewing a catalog never
enrolls the first device, claims a session or publishes content.

Assistant uses a separate manager binding. The hub checks its issuer, manager,
owner subject and binding revision on each read. Unbinding cuts off existing
links even if the same owner binds again later. Every published user turn needs
a matching receipt for the owner's text from their enrolled device. A turn
without that receipt is omitted. Only its associated final reply is eligible.
Background summaries, inspection output, tool traces, Guest conversations and
meeting sources are excluded. The manager checks all segments of a logical
conversation, including historical segments, and refuses deleted conversations.

An administrator can pair a new device and enroll it under an existing subject.
That device can manage the same Assistant shares as the subject's other enrolled
devices. Enrollment is audited. Treat access to the administration interface as
access to this trust decision.

Members refuse local enrollment and attribution. App management travels through
the existing member-to-center boundary; only the center produces trusted caller
context. Owner identities are not silently merged or imported after center changes.
Management admission reads live credential/binding rows, not the 30-second auth
cache, and holds the credential's shared Postgres row lock through the bounded
relay. Revocation takes the conflicting write lock. An operation completed before
committed revocation wins; already delivered content cannot be recalled.

## Creation receipts and source capability

The authenticated hub captures the original human submission **before** adding
project or to-do context. Its trusted `Caller` and `Submission` travel in the
existing `devicewire.NodeCall` or `assistantwire.HTTPRequest` envelope; client
headers and arbitrary node parameters cannot install them. Background/delegated
manager calls are system calls and borrow no human owner.

Sharing-authority handover follows the hub's trusted roster: its staged entries
and machines recorded as kept by their manager. Removing a kept machine from
hub.json does not remove its authority. The keeper/owner filter and live routing
generation validation still apply; reported-only machines receive no authority.
This does not change the separate handover of actual machine configuration.

A computer a member hub carries (a derived machine) is the one exception, and
only on the center. Its id is assigned by the carrier to a path, so the center
issues authority for it only while the carrier reports it and every path to it
goes through a current member whose record names that computer
(`hub/sharing_authority.go`, `meshShareBinding`). The authority row stores
those paths as its binding (`share_machine_authorities.binding`); a different
binding starts a new generation, so an id reused for another computer inherits
no ownership, claim candidate or link. Only the carrier receives this authority.
When the center stops vouching for the computer, its authority leaves the
handover and the manager answers `mesh_machine_unsupported` again. The member
hub relays the node stream unchanged and needs no newer build. The node must
advertise `share_projection.v1`, plus `share_projection_agy.v1` for Antigravity
sessions.

The manager persists a creation intent and sends opaque creation/incarnation IDs
only to nodes advertising `creation_receipt.v1`. Terminal, asynchronous, runtime
launcher and engine-runtime start returns record those IDs in node state. The
manager decoder, database DTO, state SQL and load path retain them. A matching
**persisted** state receipt reconciles ownership independently of start-reply
arrival order; failed persistence leaves ownership unbound. Resume, import,
discovery, fork and copying never claim an existing session.

Managers advertise `agent_sharing.v1`; nodes advertise `share_projection.v1` and
`creation_receipt.v1`. Old peers remain connected but cannot publish unsupported
content. Source projection is `session.share_projection` with
`{session_id,incarnation,previous?}`; the trusted inspection variant can recover
an existing node incarnation without claiming it. Clients cannot supply file paths.

### Creation outcome diagnostics

Local `share_creation` lines contain only a JSON object with `session_id`, `step`
and an allowlisted `result`. UUID and bounded synthetic session IDs are accepted;
other identifiers become `invalid`, and a not-yet-known ID becomes `pending`.
Content, owner/credential identities, creation/incarnation IDs, capabilities,
paths, machine names and raw error strings are never included. These are local
logs, not public DTOs, permissions or new durable state.

| Step | What its result establishes |
| --- | --- |
| `manager_prepare` | The intent was created, or preparation skipped/failed because storage, caller, authority, resume or node capability did not qualify. Emitted after the start reply supplies its session ID. |
| `node_reply` | Returned creation identities match the manager's prepared identities, are missing, or differ. Values themselves are not logged. |
| `node_receipt` | The real node updated memory and invoked its persistence callback, lacked a callback, or skipped the receipt. |
| `node_notify` | The one-way write was sent without durable acknowledgement, lacked a peer, or failed. Existing reconnect/switch-state handling is preserved. |
| `manager_persist` | State arrived with/without both receipt fields, its database write committed, or storage/input failed. |

`sent_unacknowledged` is deliberately not called persisted. Likewise,
`committed_with_receipt` proves the state write succeeded, not that an unknown or
mismatched intent acquired ownership. Existing database reconciliation and catalog
ownership checks remain the authority. Counts may be obtained from these fixed
step/result codes; they never use session IDs as metric labels.

For a bounded synthetic reproduction, reduce only exact-session log lines to
step/result presence and counts. Do not publish its actual identifiers or inspect
unrelated conversation logs. Missing lines from an older node or unavailable log
stream are an observability limitation, not proof that a stage did not execute.

Supported complete sources:

- Native Claude JSONL, including runtime sessions such as Paseo that name a locally
  available Claude transcript. Branch evidence and complete records are retained.
- Codex append-only `event_msg`/`item_completed` rollout records with explicit
  task-start/task-complete boundaries. Duplicate `response_item` model context
  is never published.
- Antigravity CLI conversations with a complete transcript, a listed session
  and matching node state. A pane binds to its conversation UUID. Switching
  the pane to another conversation prevents further projection from that source.

Runtime Item-only streams without a complete native source/checkpoint are denied
as `source_unsupported`; this includes runtimes whose current bridge exports only
bounded display items. Codex `history_mutation` formats are denied until their
adapter can prove branch continuity. An unknown user/peer origin is omitted, not
promoted from `role=user`. Native explicit human provenance and sanitized,
successfully delivered app-submission receipts are eligible. A receipt is not
proof of model consumption or an assistant-parent association. An asynchronous
initial-prompt registration alone leaves its submission delivery unknown; it is
omitted unless authoritative native provenance resolves it. No echo/timestamp
heuristic authorizes an ambiguous source row.

Attribution seals a complete bounded source, binds administrator/source/
incarnation/assignment, and reopens and verifies the exact checkpoint before an
append-only attestation commits. Existing ownership is immutable. Replacement,
rewrite, changed authority, stale inspection or incomplete source returns 409.
This is an administrator's explicit ownership attestation, not inferred evidence.

## Selection and DTOs

All client IDs are opaque; RFC3339 timestamps are UTC. Public and editor IDs are
share-local, not native transcript, tool or catalog IDs. Integers are revisions,
not timestamps. Swift clients should model `Selection` as an enum with exactly
these mutually exclusive shapes, optional execution with a tagged enum, and
nullable cursors/reasons explicitly rather than as empty strings.

```text
Selection = {mode:"all"}
          | {mode:"from",from_message_id:string}
          | {mode:"individual",message_ids:string[]}

PublicMessage = {message_id,role:"user"|"assistant",text,execution?:Execution[]}
Execution = {kind:"text",text}
          | {kind:"tool",tool_id,name,arguments,results:{text}[]}
          | {kind:"agent",tool_id,text}

ShareMetadata = {
  share_id,revision,content_version,selection:{mode,count},
  include_future,show_tools,open_at:"start"|"latest",created_at,updated_at,expires_at,
  status:"active"|"revoked"|"expired",
  publication_status:"frozen"|"live"|"paused",pause_reason:string|null
}
```

One selection unit is a genuine human input or a completed assistant turn's final
/latest text. Intermediate narration and proven tool associations are execution,
initially collapsed by clients. Tools-off removes the entire execution field,
including names, arguments, results and intermediate text. Thinking, attachments,
images, active cards and runtime identity metadata are structurally excluded.
The projection normalizes and sanitizes text before clipping it for display.
It removes internal markers and local paths and masks session references,
credential assignments, bearer tokens, credential-bearing URLs and private keys.
Tool output may still contain excerpts from files the Agent read. Review the
selection before publishing sensitive conversations. The viewer initially
collapses tool details and accepts a tool call that has no result yet.

Native reply timestamps and trusted submission receipt times are used only to
interleave displayed conversation content. They never prove provenance or future
eligibility and are not public DTO fields. If an adapter omits timestamps, its
native order is retained and receipt input follows it; clock skew can also affect
cross-source ordering.

## Management API

Use an enrolled ordinary device bearer header, explicit `X-Persona-Manager`, JSON
writes, and same-origin browser metadata. No cookies, URL tokens, capability-token
login, conflicting query manager, or silent default-manager fallback. Session
routes also require that the named manager currently owns the machine.

| Request | Response |
| --- | --- |
| `GET /api/v1/sessions/{mid}/{sid}/share-catalog?limit=100` | `{can_share,reason,can_include_future,snapshot_id,snapshot_version,expires_at,complete,total_messages,omitted_messages,omissions,messages:[{message_id,role,text,selectable}],next_cursor}` |
| Catalog continuation with `snapshot_id`, `cursor`, `limit` | Same sealed complete catalog; all/from resolve against the complete catalog, not loaded pages |
| `POST /api/v1/sessions/{mid}/{sid}/share-preview` | Exact proposed policy below → `{preview_id,expires_at,policy_version:1,selected_count,omitted_count,messages,next_cursor,requires_insecure_transport_ack,transport_warning}` |
| `GET /api/v1/sessions/{mid}/{sid}/share-preview/{preview_id}?cursor=&limit=100` | Same bound preview |
| `POST /api/v1/agent-shares` | 201 `{share:ShareMetadata,public_url}` |
| `GET /api/v1/agent-shares?machine=&session_id=` | `{shares:ShareMetadata[]}` for the same owner across enrolled devices |
| `GET /api/v1/agent-shares/{share_id}` | `{share,can_widen,reason}` |
| `POST /api/v1/agent-shares/{share_id}/link` | `{}` → `{share,public_url,preserved_previous}` |
| `GET /api/v1/agent-shares/{share_id}/messages?cursor=&limit=100` | `{revision,content_version,messages,next_cursor}` from sealed content, without reaching the node |
| `PATCH /api/v1/agent-shares/{share_id}` | Policy change below → `{share}` |
| `DELETE /api/v1/agent-shares/{share_id}` | `{expected_revision}` → `{share_id,revision,status:"revoked"}` |

Assistant uses `/api/v1/assistant-shares` for the same management operations,
including `POST /api/v1/assistant-shares/{share_id}/link`. Its catalogs and
previews live under `/api/v1/assistant-shares/conversations/{mid}/{sid}`.
Assistant shares always exclude tools.

A denied catalog returns no content or snapshot handles. It may indicate that
the caller can claim the session. Capability reasons include `ownership_unbound`,
`not_owner`, `owner_enrollment_required`, `source_unsupported`, `source_incomplete`,
`source_limit`, `authority_unavailable` and `manager_unsupported`.

The owner can publish directly from a complete, unexpired catalog snapshot
or request a preview on demand. The preview request specifies the exact policy.

```json
{"operation":"create","snapshot_id":"<opaque>","snapshot_version":"<opaque>","selection":{"mode":"all"},"include_future":false,"show_tools":false,"expires_in_days":3}
```

When using a preview, send its ID, policy version and sensitivity confirmation.
The preview belongs to the requesting owner and must match the selection,
session, policy and current authority. A direct creation omits those three
fields. Both paths require an explicit publish action and the HTTP confirmation
when applicable.

```json
{"client_request_id":"<UUID>","machine":"<opaque>","session_id":"<opaque>","snapshot_id":"<opaque>","snapshot_version":"<opaque>","selection":{"mode":"all"},"include_future":false,"show_tools":false,"expires_in_days":3,"acknowledgement":{"sensitive_content":true,"policy_version":1,"preview_id":"<opaque>","insecure_transport":true}}
```

Future messages and tools default off. `open_at` defaults to `start` and can be
set to `latest` without changing the selection. The lifetime defaults to 3 days.
Only 1, 3, 7 and 30 days are accepted. Later expiry is capped at creation plus
30 days. An identical creation replay returns 409 `creation_already_committed`
with tokenless metadata. Reusing the UUID for a changed request returns 409
`idempotency_conflict`.

Each capability encodes a 16-byte opaque routing handle and 32 cryptographically
random bytes as 64 base64url characters. The manager looks up SHA-256 of the
complete token. It stores the recoverable copy as AES-256-GCM ciphertext in
`token_sealed`, with key material outside Postgres. HKDF-SHA256 derives separate
keys for link encryption and pagination signatures. AES-GCM authenticates the
share ID as additional data. The manager can still decrypt older ciphertext
without that binding and upgrades it on rewrap. Only the active share's owner
can receive `public_url` in list or detail
metadata after the manager verifies the token hash, routing handle and expiry.

The manager migration `20261207174225_agent_share_recoverable_links.sql` keeps
every existing primary hash. For an active historical hash-only row, the owner
can POST to its link endpoint to issue one additional token. The manager records
its unique `secondary_token_hash` and encrypted copy. The original link keeps
working, and subsequent calls return the same additional link. An unrecoverable
existing secondary link returns `share_link_unrecoverable` without replacing the
hash. Revocation clears the recoverable copy and invalidates both links. To
disable publication, remove the active origin and any fallback. Revoke unwanted
links before re-enabling the site.

Update preview uses `operation:"update"`, `share_id`, `expected_revision`,
`expected_content_version`, proposed optional `include_future`, `show_tools`,
`expires_at`, and optionally all three catalog/selection replacement fields.
Omitted policy fields preserve existing values. Without replacement, omit all
catalog/selection fields; the server uses the sealed selections.

Safe PATCH narrowing needs only `expected_revision`, optional
`remove_message_ids` (editor IDs), `show_tools:false`, `include_future:false`, or
a shorter `expires_at`. It works without the source or current source authority.
Replacement, enabling tools or future messages, reactivation and expiry extension
require the expected content version or a matching bound preview. The web editor
requests a preview for these changes.
`remove_message_ids` and selection replacement are mutually exclusive.
Policy changes advance revision; public content changes advance content version.
Revoked and expired capabilities cannot be revived.

## Future publication and public read

The manager retains a durable incarnation, adapter version, opaque source/branch
identity, complete-record boundary, observed physical EOF, accepted-prefix hash,
partial-prefix evidence, submission sequence, first-seen identities, exclusions,
and enabled-window frontier. Every ingestion rehashes the accepted prefix even
when size/inode is unchanged. A row begun before enable-time EOF is old even if
its newline or final answer arrives later. Pending receipts/completions keep their
first-seen eligibility. Only finalized complete logical messages are appended.

Creation with future-on captures a fresh frontier separately from the historical
preview: content between snapshot and enable-time frontier is not silently added.
Reactivation similarly skips the disabled interval. Future-off freezes content.
Unverifiable continuity, rewind/rewrite, replacement or limits pause publication
and retain sealed history. A bounded durable scheduler visits up to 100 queued
shares per cycle, rotating by last ingestion time; ordinary cadence is 15 seconds,
not a latency guarantee under unavailable or slow nodes. It never changes Follow
state or opens an anonymous terminal subscription.

The viewer opens `GET /share/{token}`. Both GET and HEAD check the same active
publication before returning page metadata. A `meta=1` read returns only the
sanitized title when available. The hub escapes it before inserting it into
the document. The viewer requests its first window with
`GET /api/public/agent-shares/{token}?from=default&limit=30`.

```text
{revision,content_version,created_at,expires_at,publication_status,target_kind,
 total_messages,open_at,poll_after_seconds:15|30,messages:PublicMessage[],
 before_cursor:string|null,after_cursor:string|null,has_older,has_newer}
```

Use one position parameter per request. `from` accepts `default`, `start` or
`latest`. `before` and `after` take signed cursors bound to the token hash, share
ID, revision, content version and position. `around` accepts a public message
ID from this selection. The manager applies current privacy rules to stored
Agent and Assistant messages before computing positions and counts, including
for historical links. A missing or filtered anchor opens the configured first page.
Opening at the end or paging back can never expand the published selection.
The viewer preserves the reading position when it prepends older messages.
Legacy requests without a position or with `cursor` still return `next_cursor`.
Those stored cursor handles expire after five minutes.

Public reads consume prepared Postgres content only. The token selects one original
manager routing identity, with no fan-out/default fallback. Manager removal retires
its handle permanently; machine moves and remove/recreate advance assignment
identity. Every successful public response carries separate private authority
metadata in the bus envelope; the hub verifies it against the current authoritative
roster and removes it. Moving a machine back does not revive old capabilities.
Unknown authority, a removed binding, invalid token, revocation and expiry all
return the same generic 404 before cursor validation. A stale revision or
content version on a valid link returns 409 `share_changed`.

The independent viewer renders Markdown with GFM, CJK support and local syntax
highlighting. Raw HTML stays text and images become links. It loads no external
resources, authenticated application code, workers or telemetry. Requests use
`credentials:"omit"`, `cache:"no-store"`, rejected redirects, one poll in flight,
15-second live or 30-second static validation, hidden-tab pause, stale-content
hiding before resume validation, local-expiry clearing, response fencing and
Retry-After/backoff. No token or shared content is persisted in the browser.

Budgets: 64 KiB write bodies; 1,000 explicit IDs; 20 active shares per subject per
manager store; 1,000 retained shares per subject. Quota counts use scalar indexed
state, and lists read only prepared metadata headers (32 KiB maximum per header),
never every retained publication body. The header, active flag and sealed body
commit together; each listed header is checked against current session ownership.
Complete source 16 MiB / 10,000
logical messages; complete component 1 MiB; displayed text 32 KiB after sanitizing;
public page 100 messages / 512 KiB; stored publication 16 MiB / 10,000 messages;
256 transient handles per actor/kind and 64 MiB transient actor data. Anonymous
admission is IP 60/min burst 20, token-hash 120/min burst 30, concurrency 32, with
bounded TTL limiter storage that evicts its least recently seen source rather
than refusing everyone. IPv6 sources count per /64; malformed capabilities spend
only the source budget. At most two owner-admitted management relays run at once
(others wait up to 3 seconds, then get 429 `busy`), preserving hub pool capacity.
Ownership checks within a share transaction reuse its connection, so readers
waiting for the writer fence never need an extra pool connection. Node projections
run outside that fence; commit compares revision, content version and frontier
hash. Committed creation retries and unchanged-future narrowing do not need a live
node. Limits fail closed; they are not hub-global owner
quotas across independent manager databases.

## Security verification checklist

Use synthetic sessions only. `spec/fixtures/agent-sharing.json` is the shared DTO
fixture; real database tests run through `dbtest.Main` against an isolated test
fixture, never the production database.

- OWASP API1/BOLA: two subjects cannot inspect, mutate or enumerate each other's
  shares; two explicitly enrolled devices of one subject can manage the same share.
- API2/authentication: live DB admission, every credential revocation path,
  cross-process admission lock, forged caller/submission, unbound legacy sessions.
- API3/property exposure: no native IDs, cookies, execution with tools off,
  hidden peer/child messages, thinking, attachments, credentials or private-key blocks.
- API4/resource use: source/component/body/page/storage/handle/owner quotas,
  limiter bursts, concurrency/deadlines and scheduler rotation.
- API5/function authorization: closed admin/CSRF boundary, ordinary enrolled device
  management only, exact anonymous exemption in direct and center dispatch.
- API6/sensitive flows: preview bound to policy/actor/incarnation/assignment/revisions,
  owner-only link recovery, preserved historical hashes, scoped cursors, and
  immediate loss of access after expiry, revocation or unbinding.
- API8/configuration: independent HTTP or HTTPS origin, HTTP warning/ack, missing
  public build, strict CSP/security headers on success/error/panic, no app fallback.
- API9/inventory: explicit manager/node capabilities and honest source denials,
  consistent web/Android/Apple DTOs and opaque revision cursors.
- API10/unsafe upstream consumption: coherent complete source capture, rehash on
  same-length rewrite, partial EOF/first-seen frontiers, response-body bounds and
  positive relay-header policy. No arbitrary manager error text reaches public JSON.

Synthetic local tests are not evidence of a deployed commit, an installed client,
an anonymous production browser, or a delivered runtime prompt. Those checks
remain separate acceptance steps after local verification and merge.
