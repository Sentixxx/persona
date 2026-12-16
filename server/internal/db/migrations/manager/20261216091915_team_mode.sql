-- Team mode for the main conversation (docs/assistant/team-mode.md): a pure-API front conversation routes the owner's
-- requests to the existing CLI conversations (the main one, project leaders) through directives it emits.
-- The front's own messages live in conversation_histories / conversation_items under its id; these tables hold
-- what the history cannot: the front's turn state, its routes and its directive ledger.

CREATE TABLE team_conversations (
 id text PRIMARY KEY,
 machine_id text NOT NULL,
 role text NOT NULL DEFAULT 'main_front' CHECK (role IN ('main_front')),
 title text NOT NULL DEFAULT '',
 api_pool text NOT NULL DEFAULT '',
 summary text NOT NULL DEFAULT '',
 summary_through_seq integer NOT NULL DEFAULT 0 CHECK (summary_through_seq >= 0),
 policy jsonb NOT NULL DEFAULT '{}',
 turn_seq integer NOT NULL DEFAULT 0 CHECK (turn_seq >= 0),
 turn_state text NOT NULL DEFAULT 'idle' CHECK (turn_state IN ('idle','running')),
 turn_trigger text NOT NULL DEFAULT '',
 auto_hops integer NOT NULL DEFAULT 0 CHECK (auto_hops >= 0),
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 archived_at timestamptz
);

-- One live main front per manager database.
CREATE UNIQUE INDEX team_conversations_main_front ON team_conversations (role) WHERE archived_at IS NULL;

CREATE TABLE team_routes (
 id text PRIMARY KEY,
 conversation text NOT NULL REFERENCES team_conversations(id) ON DELETE CASCADE,
 route_key text NOT NULL,
 -- symbolic routes resolve their target when a directive is dispatched (the current main conversation, a project's
 -- current leader); pinned routes name one execution conversation.
 kind text NOT NULL CHECK (kind IN ('symbolic_main','symbolic_project','pinned')),
 exec_machine text NOT NULL DEFAULT '',
 exec_session text NOT NULL DEFAULT '',
 project_id text NOT NULL DEFAULT '',
 todo_id text NOT NULL DEFAULT '',
 harness jsonb NOT NULL DEFAULT '{}',
 state text NOT NULL DEFAULT 'idle' CHECK (state IN ('starting','busy','idle','closed','broken')),
 -- the last execution reply digested into the front, so a settle that fires twice is digested once
 last_digest_machine text NOT NULL DEFAULT '',
 last_digest_session text NOT NULL DEFAULT '',
 last_digest_seq integer NOT NULL DEFAULT 0,
 created_at timestamptz NOT NULL DEFAULT now(),
 last_used_at timestamptz NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX team_routes_open_key ON team_routes (conversation, route_key) WHERE state <> 'closed';
-- A pinned execution conversation belongs to one front only.
CREATE UNIQUE INDEX team_routes_pinned_target ON team_routes (exec_machine, exec_session) WHERE kind = 'pinned';

CREATE TABLE team_directives (
 conversation text NOT NULL REFERENCES team_conversations(id) ON DELETE CASCADE,
 turn_seq integer NOT NULL,
 directive_id text NOT NULL,
 op text NOT NULL CHECK (op IN ('delegate','ask_user')),
 payload jsonb NOT NULL,
 decision jsonb NOT NULL DEFAULT '{}',
 route_id text NOT NULL DEFAULT '',
 once_id text NOT NULL,
 resolved_machine text NOT NULL DEFAULT '',
 resolved_session text NOT NULL DEFAULT '',
 state text NOT NULL CHECK (state IN ('proposed','awaiting_approval','dispatching','dispatched','settled','rejected','failed')),
 error text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 dispatched_at timestamptz,
 PRIMARY KEY (conversation, turn_seq, directive_id)
);

CREATE UNIQUE INDEX team_directives_once ON team_directives (once_id);
CREATE INDEX team_directives_open ON team_directives (conversation, state)
 WHERE state IN ('proposed','awaiting_approval','dispatching');
