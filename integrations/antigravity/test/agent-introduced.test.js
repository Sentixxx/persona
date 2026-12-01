import test from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { createSummaryStateStore, isAgentIntroducedHead } from "../lib/summary-db.js";

test("isAgentIntroducedHead and summary-db hierarchy columns with legacy fallback", () => {
  assert.equal(isAgentIntroducedHead([{ type: "USER_INPUT", source: "USER_EXPLICIT", content: "hi" }]), false);
  assert.equal(isAgentIntroducedHead([{ type: "USER_INPUT", source: "SYSTEM", content: "wake" }]), false);
  assert.equal(isAgentIntroducedHead([{ type: "SYSTEM_MESSAGE", content: "[Message] sender=11111111-2222-3333-4444-555555555555" }]), true);
  assert.equal(isAgentIntroducedHead([{ type: "USER_INPUT", source: "SUBAGENT", content: "task" }]), true);
  const dir = mkdtempSync(join(tmpdir(), "agy-summary-agent-intro-"));
  try {
    const modern = join(dir, "m.db"), legacy = join(dir, "l.db");
    const db = new DatabaseSync(modern);
    db.exec("CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT, parent_conversation_id TEXT, nesting_depth INTEGER, agent_name TEXT)");
    const ins = db.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?,?,?,?)");
    ins.run("c1", "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "W", "[]", "2026-12-01T00:00:00Z", "p1", 1, "w1");
    ins.run("r1", "CASCADE_RUN_STATUS_IDLE", 0, 0, 2, "M", "[]", "2026-12-01T00:00:00Z", "", 0, "");
    db.close();
    const s = createSummaryStateStore(modern), st = s.states();
    assert.deepEqual([st.get("c1").parent_conversation_id, st.get("c1").nesting_depth, st.get("r1").nesting_depth], ["p1", 1, 0]);
    s.close();
    const ldb = new DatabaseSync(legacy);
    ldb.exec("CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)");
    ldb.prepare("INSERT INTO conversation_summaries VALUES (?,?,?,?,?,?,?,?)").run("o1", "CASCADE_RUN_STATUS_IDLE", 0, 0, 1, "Old", "[]", "2026-12-01T00:00:00Z");
    ldb.close();
    const ls = createSummaryStateStore(legacy);
    assert.deepEqual([ls.get("o1").title, ls.get("o1").parent_conversation_id], ["Old", undefined]);
    ls.close();
  } finally { rmSync(dir, { recursive: true, force: true }); }
});
