import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`

async function fixture(t) {
  const directory = mkdtempSync(join(tmpdir(), 'agy-append-cursor-'))
  writeFileSync(join(directory, 'updates.jsonl'), '')
  writeFileSync(join(directory, 'calls.jsonl'), '')
  const win = process.platform === 'win32'
  const binary = join(directory, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${directory}' "$@"\n`)
  chmodSync(binary, 0o700)
  mkdirSync(join(directory, 'config/brain', RAW), { recursive: true })
  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({
    ...(win ? { agyBin: process.execPath, agyArgs: [FAKE, directory, 'acp'] } : { agyBin: binary }),
    agyDir: join(directory, 'config'),
    home: directory,
    socketPath: node.path,
    exportPollMs: 40,
    watchPollMs: 40,
    log: () => {},
  })
  t.after(async () => { await runtime.stop(); rmSync(directory, { recursive: true, force: true }) })
  runtime.start()
  await node.ready
  await node.peer.call('session.start', { cwd: directory })
  await until('initial session listed', () => node.last('runtime.sessions')?.sessions.find((s) => s.session_id === SESSION))
  const calls = () => readFileSync(join(directory, 'calls.jsonl'), 'utf8').split('\n').filter(Boolean).map(JSON.parse)
  const update = (value) => appendFileSync(join(directory, 'updates.jsonl'), `${JSON.stringify(value)}\n`)
  const promptCount = (count) => until(`${count} prompts started`, () => calls().filter((r) => r.method === 'session/prompt').length === count, 15_000)
  return { node, runtime, directory, update, promptCount }
}

test('unwatched live thinking updates keep lastPushedSeq and dirtyLiveSeqs intact until a watcher subscribes', { timeout: 20_000 }, async (t) => {
  const { node, directory, update, promptCount } = await fixture(t)
  const logs = join(directory, 'config', 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const writeExport = (steps) => writeFileSync(file, `${steps.map((s) => JSON.stringify(s)).join('\n')}\n`)
  const t1 = '2026-11-30T10:00:00.000Z'
  const t2 = '2026-11-30T10:01:00.000Z'

  writeExport([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'seed prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, content: 'seed reply' },
  ])
  const seed = await node.peer.call('session.items', { session_id: SESSION, limit: 10 })
  assert.equal(seed.to_seq, 2)

  // Start watching at seq 2, then unwatch right before a turn emits thinking and completes.
  await node.peer.call('session.watch', { session_id: SESSION, since_seq: 2 })
  await node.peer.call('session.unwatch', { session_id: SESSION })

  await node.peer.call('session.send', { session_id: SESSION, text: 'unwatched question', client_msg_id: 'cmid-unwatched-1' })
  await promptCount(1)
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'First thought chunk. ' } })
  // Wait long enough for the 150ms thoughtTimer -> syncTranscriptAppend to fire while unwatched.
  await until('live synthetic thinking visible on items read', async () => {
    const page = await node.peer.call('session.items', { session_id: SESSION, limit: 10 })
    return page.items.some((it) => it.kind === 'thinking' && it.text.includes('First thought chunk.'))
  }, 5_000)
  // Now append a second thought chunk on the same live step (marks dirtyLiveSeqs while unwatched).
  update({ sessionUpdate: 'agent_thought_chunk', content: { type: 'text', text: 'Second thought chunk.' } })
  await until('second thought chunk reflected on items read', async () => {
    const page = await node.peer.call('session.items', { session_id: SESSION, limit: 10 })
    return page.items.some((it) => it.kind === 'thinking' && it.text.includes('Second thought chunk.'))
  }, 5_000)

  // Nothing should have been pushed while unwatched.
  assert.equal(node.all('session.items').length, 0)

  // Re-establish watch from tip (since_seq: 0 -> cursorOf picks up current live to_seq without replaying).
  // Because dirtyLiveSeqs was NOT discarded while unwatched, the next sync pushes the updated thinking item,
  // and finishing + exporting the turn pushes the completed final answer.
  await node.peer.call('session.watch', { session_id: SESSION, since_seq: 0 })

  update({ sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: 'Final unwatched-gap reply.' } })
  writeExport([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'seed prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, content: 'seed reply' },
    { step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t2, content: 'unwatched question' },
    { step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t2, thinking: 'First thought chunk. Second thought chunk.', content: 'Final unwatched-gap reply.' },
  ])
  update({ end: true })

  await until('final reply delivered over session.items after rewatch', () =>
    node.all('session.items').some((batch) =>
      (batch.items ?? []).some((it) => it.role === 'assistant' && it.kind === 'text' && it.text === 'Final unwatched-gap reply.')),
  5_000)
})

test('unwatched same-seq completion does not advance lastPushedHistory/lastPushedSeq so rewatching from tip still pushes it', { timeout: 20_000 }, async (t) => {
  const { node, runtime, directory } = await fixture(t)
  const logs = join(directory, 'config', 'brain', RAW, '.system_generated', 'logs')
  mkdirSync(logs, { recursive: true })
  const file = join(logs, 'transcript_full.jsonl')
  const writeExport = (steps) => writeFileSync(file, `${steps.map((s) => JSON.stringify(s)).join('\n')}\n`)
  const t1 = '2026-11-30T10:00:00.000Z'

  // Seed step 1 as RUNNING thinking-only (seq 2), establish watch so lastPushedSeq=2 and lastPushedHistory=h1.
  writeExport([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'seed prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'RUNNING', created_at: t1, thinking: 'Working...', content: '' },
  ])
  await node.peer.call('session.watch', { session_id: SESSION, since_seq: 0 })
  await until('initial watched poll records baseline', () => {
    runtime.pollAppend(RAW)
    return true
  })
  await node.peer.call('session.unwatch', { session_id: SESSION })

  // While unwatched, step 1 completes in place at the same seq=2 with final answer text (changing history token).
  writeExport([
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: t1, content: 'seed prompt' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: t1, thinking: 'Working...', content: 'Completed in place while unwatched.' },
  ])
  // Trigger sync while unwatched: rt.append returns false, so lastPushedSeq/lastPushedHistory MUST NOT advance.
  runtime.pollAppend(RAW)
  assert.equal(node.all('session.items').length, 0)

  // Rewatch with since_seq: 0 (cursorOf only reads tip without replaying).
  // Because lastPushedHistory stayed at the pre-completion token, the first watched poll still detects
  // the unpushed change and delivers the completed reply via session.items.
  await node.peer.call('session.watch', { session_id: SESSION, since_seq: 0 })
  await until('rewatch delivers same-seq completion without losing cursor', () =>
    node.all('session.items').some((batch) =>
      (batch.items ?? []).some((it) => it.role === 'assistant' && it.kind === 'text' && it.text === 'Completed in place while unwatched.')),
  5_000)
})
