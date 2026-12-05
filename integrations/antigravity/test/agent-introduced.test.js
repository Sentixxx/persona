import test from "node:test";
import assert from "node:assert/strict";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { DatabaseSync } from "node:sqlite";
import { createSummaryStateStore, isAgentIntroducedHead, subagentFallbackTitle, subagentHeadMeta } from "../lib/summary-db.js";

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

test("subagentHeadMeta and subagentFallbackTitle derive readable titles for nested teamwork subagents", () => {
  const rootId = "047bca10-f3b4-4c78-a726-afe5a2d7e1c2";
  const leadId = "54fbae59-3976-4b85-8309-d0ef9f89fe97";
  const interviewerId = "5a91a532-b7fb-4244-9c00-e1c488373957";

  assert.deepEqual(
    subagentHeadMeta([{ type: "USER_INPUT", source: "USER_EXPLICIT", content: "hello" }]),
    { parentId: "", prompt: "" },
  );

  const leadMeta = subagentHeadMeta([
    {
      type: "SYSTEM_MESSAGE",
      source: "SYSTEM",
      content: `Notice\n\n<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-05T18:32:41Z sender=${rootId} priority=HIGH content=Start implementation\n\n---\nContext details\n</SYSTEM_MESSAGE>`,
    },
  ]);
  assert.deepEqual(leadMeta, { parentId: rootId, prompt: "Start implementation" });

  const interviewerMeta = subagentHeadMeta([
    {
      type: "SYSTEM_MESSAGE",
      source: "SYSTEM",
      content: `<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-05T18:33:11Z sender=${leadId} priority=HIGH content=Teamwork state folder: /tmp/teamwork/interviewer\nRelay to: ${rootId}\nParameters: none\nReview scope and requirements\n</SYSTEM_MESSAGE>`,
    },
  ]);
  assert.deepEqual(interviewerMeta, { parentId: leadId, prompt: "Review scope and requirements" });

  const states = new Map([
    [rootId, { conversation_id: rootId, title: "Componentization Comparison", parent_conversation_id: "", nesting_depth: 0, agent_name: "" }],
    [leadId, { conversation_id: leadId, title: "", parent_conversation_id: rootId, nesting_depth: 1, agent_name: "teamwork" }],
    [interviewerId, { conversation_id: interviewerId, title: "", parent_conversation_id: leadId, nesting_depth: 2, agent_name: "teamwork_interviewer" }],
  ]);

  assert.equal(
    subagentFallbackTitle({ rawId: leadId, native: states.get(leadId), states, headMeta: leadMeta }),
    "teamwork \u00b7 Componentization Comparison",
  );
  assert.equal(
    subagentFallbackTitle({ rawId: interviewerId, native: states.get(interviewerId), states, headMeta: interviewerMeta }),
    "teamwork_interviewer \u00b7 Componentization Comparison",
  );

  // Generic subagent without agent_name uses its opening task prompt.
  assert.equal(
    subagentFallbackTitle({
      rawId: "aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee",
      native: { parent_conversation_id: rootId, nesting_depth: 1, agent_name: "" },
      states,
      headMeta: { parentId: rootId, prompt: "Audit auth middleware" },
    }),
    "Audit auth middleware",
  );

  // Cycle-safe ancestor walk when parent has no title.
  const cycA = "11111111-1111-4111-8111-111111111111";
  const cycB = "22222222-2222-4222-8222-222222222222";
  const cycStates = new Map([
    [cycA, { conversation_id: cycA, title: "", parent_conversation_id: cycB, agent_name: "teamwork" }],
    [cycB, { conversation_id: cycB, title: "", parent_conversation_id: cycA, agent_name: "" }],
  ]);
  assert.equal(
    subagentFallbackTitle({ rawId: cycA, native: cycStates.get(cycA), states: cycStates, headMeta: { parentId: cycB, prompt: "" } }),
    "teamwork",
  );
});
