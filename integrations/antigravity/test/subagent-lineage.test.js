import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { subagentParentOf } from '../lib/summary-db.js'

test('subagentParentOf extracts sender uuid from opening agent-introduced step only', () => {
  const parent = '11111111-1111-4111-8111-111111111111'
  assert.equal(
    subagentParentOf([{ type: 'SYSTEM_MESSAGE', content: `[Message] timestamp=2026-12-09T08:00:00Z sender=${parent} priority=HIGH content=go` }]),
    parent,
  )
  assert.equal(
    subagentParentOf([{ type: 'USER_INPUT', source: 'USER_EXPLICIT', content: `sender=${parent}` }]),
    '',
  )
  assert.equal(
    subagentParentOf([{ type: 'USER_INPUT', source: 'SYSTEM', content: `sender=${parent}` }]),
    '',
  )
  assert.equal(subagentParentOf([]), '')
})

test('native agy subagents report is_subagent, parent_session_id, and root_session_id', { timeout: 30_000 }, async (t) => {
  const rootId = '11111111-1111-4111-8111-111111111111'
  const childId = '22222222-2222-4222-8222-222222222222'
  const grandChildId = '33333333-3333-4333-8333-333333333333'
  const senderOnlyChildId = '44444444-4444-4444-8444-444444444444'

  const home = mkdtempSync(join(tmpdir(), 'agy-subagent-lineage-'))
  const agyDir = join(home, 'settings')
  mkdirSync(agyDir)
  writeFileSync(join(agyDir, 'settings.json'), JSON.stringify({ model: 'test-model' }))
  writeFileSync(join(home, 'catalog.json'), JSON.stringify({ models: [{ modelId: 'test-model', name: 'Test' }] }))
  writeFileSync(join(home, 'calls.jsonl'), '')
  const agyBin = join(home, 'agy')
  const fake = fileURLToPath(new URL('./fake-acp-models.mjs', import.meta.url))
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${fake}' '${home}' "$@"\n`, { mode: 0o700 })

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec(`CREATE TABLE conversation_summaries (
    conversation_id TEXT PRIMARY KEY,
    status TEXT,
    not_fully_idle NUMERIC,
    killed NUMERIC,
    step_count INTEGER,
    title TEXT,
    workspace_uris TEXT,
    last_modified_time TEXT,
    parent_conversation_id TEXT,
    nesting_depth INTEGER,
    agent_name TEXT
  )`)

  const writeTranscript = (id, steps) => {
    const logs = join(agyDir, 'brain', id, '.system_generated', 'logs')
    mkdirSync(logs, { recursive: true })
    writeFileSync(join(logs, 'transcript_full.jsonl'), steps.map(s => JSON.stringify(s)).join('\n') + '\n')
  }

  writeTranscript(rootId, [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: '2026-12-09T08:00:00.000Z', content: 'run' },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-09T08:00:01.000Z', content: 'ok' },
  ])
  writeTranscript(childId, [
    { step_index: 0, type: 'SYSTEM_MESSAGE', status: 'DONE', created_at: '2026-12-09T08:00:02.000Z', content: `[Message] sender=${rootId} content=subtask` },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-09T08:00:03.000Z', content: 'done' },
  ])
  writeTranscript(grandChildId, [
    { step_index: 0, type: 'SYSTEM_MESSAGE', status: 'DONE', created_at: '2026-12-09T08:00:04.000Z', content: `[Message] sender=${childId} content=nested` },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-09T08:00:05.000Z', content: 'done' },
  ])
  writeTranscript(senderOnlyChildId, [
    { step_index: 0, type: 'SYSTEM_MESSAGE', status: 'DONE', created_at: '2026-12-09T08:00:06.000Z', content: `[Message] sender=${rootId} content=fallback` },
    { step_index: 1, type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-09T08:00:07.000Z', content: 'done' },
  ])

  const ins = db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, 2, ?, ?, ?, ?, ?, ?)')
  ins.run(rootId, 'CASCADE_RUN_STATUS_IDLE', 'Root Session', '[]', '2026-12-09T08:00:01Z', '', 0, '')
  ins.run(childId, 'CASCADE_RUN_STATUS_IDLE', '', '[]', '2026-12-09T08:00:03Z', rootId, 1, 'research')
  ins.run(grandChildId, 'CASCADE_RUN_STATUS_IDLE', '', '[]', '2026-12-09T08:00:05Z', childId, 2, 'self')
  ins.run(senderOnlyChildId, 'CASCADE_RUN_STATUS_IDLE', '', '[]', '2026-12-09T08:00:07Z', '', 0, '')
  db.close()

  const n = await startFakeNode(t)
  const runtime = createAgyRuntime({ home, agyDir, agyBin, personadBin: join(home, 'missing'), socketPath: n.path, log: () => {} })
  runtime.start()
  t.after(async () => { await runtime.stop(); rmSync(home, { recursive: true, force: true }) })
  await n.ready

  const row = (id) => n.last('runtime.sessions')?.sessions.find(s => s.session_id === `agy-${id}`)
  await until('all four conversations listed', () => row(rootId) && row(childId) && row(grandChildId) && row(senderOnlyChildId))

  assert.equal(row(rootId).is_subagent, undefined)
  assert.equal(row(rootId).parent_session_id, undefined)

  assert.equal(row(childId).is_subagent, true)
  assert.equal(row(childId).agent_introduced, true)
  assert.equal(row(childId).parent_session_id, `agy-${rootId}`)
  assert.equal(row(childId).root_session_id, `agy-${rootId}`)

  assert.equal(row(grandChildId).is_subagent, true)
  assert.equal(row(grandChildId).agent_introduced, true)
  assert.equal(row(grandChildId).parent_session_id, `agy-${childId}`)
  assert.equal(row(grandChildId).root_session_id, `agy-${rootId}`)

  assert.equal(row(senderOnlyChildId).is_subagent, true)
  assert.equal(row(senderOnlyChildId).agent_introduced, true)
  assert.equal(row(senderOnlyChildId).parent_session_id, `agy-${rootId}`)
  assert.equal(row(senderOnlyChildId).root_session_id, `agy-${rootId}`)
})
