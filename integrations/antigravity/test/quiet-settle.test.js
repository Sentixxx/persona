import assert from 'node:assert/strict'
import { appendFileSync, chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { DatabaseSync } from 'node:sqlite'
import { test } from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { readTranscript } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

const RAW = '11111111-2222-4333-8444-555555555555'
const SESSION = `agy-${RAW}`
const AT = '2026-11-27T01:00:00Z'
const POLL_MS = 20
const QUIET_MS = 600_000
const REPLY = 'All checks passed. The build is still running.'
const PREFIX = 'All checks passed.'

async function setupRuntime(t, { promptHandler, scenario = {}, rewound = false, options = {} }) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-quiet-settle-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const agyDir = join(dir, 'agy')
  const cwd = join(dir, 'work')
  const brainDir = join(agyDir, 'brain', RAW)
  const logsDir = join(brainDir, '.system_generated', 'logs')
  const cacheDir = join(agyDir, 'cache')
  mkdirSync(logsDir, { recursive: true })
  mkdirSync(cacheDir, { recursive: true })
  mkdirSync(cwd, { recursive: true })

  const transcriptPath = join(logsDir, 'transcript_full.jsonl')
  const completionPath = join(brainDir, '.persona-turn-completion')
  const callsPath = join(dir, 'calls.jsonl')
  writeFileSync(callsPath, '')
  const initialSteps = [
    { step_index: 0, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', created_at: AT, content: '<USER_REQUEST>\nhi\n</USER_REQUEST>' },
    { step_index: 1, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', created_at: AT, content: 'Earlier reply.', input_tokens: 4000, cache_read_tokens: 246000, output_tokens: 100 },
  ]
  const initialExport = initialSteps.map((s) => JSON.stringify(s)).join('\n') + '\n'
  writeFileSync(transcriptPath, initialExport)
  if (rewound) {
    appendFileSync(transcriptPath, JSON.stringify({ ...initialSteps[1], created_at: '2026-11-28T01:00:00Z', content: 'Replacement reply.' }) + '\n')
  }

  const dbPath = join(agyDir, 'conversation_summaries.db')
  const db = new DatabaseSync(dbPath)
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle NUMERIC, killed NUMERIC, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.prepare('INSERT INTO conversation_summaries VALUES (?, ?, 0, 0, ?, ?, ?, ?)').run(RAW, 'CASCADE_RUN_STATUS_IDLE', initialSteps.length, 'Quiet Test', JSON.stringify([`file://${cwd}`]), AT)
  db.close()

  writeFileSync(join(cacheDir, 'conversation_metadata.json'), JSON.stringify({
    conversations: { [RAW]: { title: 'Quiet Test', workspace: cwd, last_modified: AT } },
  }))

  const fakeScriptPath = join(dir, 'fake-agy.mjs')
  const fakeBin = join(dir, 'fake-agy')
  const fakeScript = `import { appendFileSync, existsSync } from 'node:fs'
import { createInterface } from 'node:readline'

if (process.argv.includes('models')) { console.log('test-model\\tTest Model'); process.exit(0) }
const send = (msg) => process.stdout.write(JSON.stringify({ jsonrpc: '2.0', ...msg }) + '\\n')
const rl = createInterface({ input: process.stdin })
let promptIndex = 0
const ctx = { rawId: ${JSON.stringify(RAW)}, transcriptPath: ${JSON.stringify(transcriptPath)}, scenario: ${JSON.stringify(scenario)}, appendFileSync,
  waitForRelease: (reply) => {
    const check = setInterval(() => {
      if (!existsSync(ctx.transcriptPath + '.release')) return
      clearInterval(check)
      reply()
    }, 20)
  },
}
rl.on('line', (line) => {
  if (!line.trim()) return
  const msg = JSON.parse(line)
  if (msg.method) appendFileSync(${JSON.stringify(callsPath)}, JSON.stringify(msg.method) + '\\n')
  if (msg.method === 'initialize') return send({ id: msg.id, result: { protocolVersion: 1 } })
  if (msg.method === 'session/load') return send({ id: msg.id, result: { currentModeId: 'bypassPermissions' } })
  if (msg.method === 'session/prompt') {
    const idx = promptIndex++
    const text = (msg.params?.prompt || []).map((b) => b.text || '').join('\\n').trim()
    const handle = ${promptHandler.toString()}
    return handle({ msg, idx, text, send, ctx })
  }
  send({ id: msg.id, result: {} })
})
`
  writeFileSync(fakeScriptPath, fakeScript)
  writeFileSync(fakeBin, `#!/bin/sh\nexec "${process.execPath}" "${fakeScriptPath}" "$@"\n`)
  chmodSync(fakeBin, 0o755)

  const node = await startFakeNode(t)
  const runtimeOptions = {
    home: dir,
    agyDir,
    agyBin: fakeBin,
    socketPath: node.path,
    exportPollMs: POLL_MS,
    transient401RetryDelayMs: 20,
    retryMs: 50,
    promptInactivityMs: 600_000,
    ...options,
  }
  const startRuntime = () => {
    const runtime = createAgyRuntime(runtimeOptions)
    runtime.start()
    t.after(() => runtime.stop())
    return runtime
  }
  const runtime = startRuntime()
  await node.ready
  const row = () => node.last('runtime.sessions')?.sessions?.find((s) => s.session_id === SESSION)
  await until('runtime registered', () => !!row())
  return {
    node, row, brainDir, transcriptPath, completionPath, initialExport,
    calls: () => readFileSync(callsPath, 'utf8').split('\n').filter(Boolean).map(JSON.parse),
    release: () => writeFileSync(transcriptPath + '.release', ''),
    restart: async () => {
      await runtime.stop()
      const before = node.all('runtime.sessions').length
      startRuntime()
      await until('a fresh runtime published its session list', () => node.all('runtime.sessions').length > before)
    },
  }
}

// The native prompt stays open for the entire test, including when a second input is steered into it.
function holdPrompt({ msg, idx, send, ctx }) {
  if (idx !== 0) return
  const sessionId = msg.params.sessionId
  const { chunk, ask } = ctx.scenario
  if (chunk) send({ method: 'session/update', params: {
    sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text: chunk } },
  } })
  if (ask === 'permission') send({ id: 'perm-1', method: 'session/request_permission', params: {
    sessionId,
    toolCall: { toolCallId: 'call-1', title: 'Read notes', kind: 'read', rawInput: { path: 'notes.txt' } },
    options: [{ optionId: 'allow', kind: 'allow_once', name: 'Allow' }, { optionId: 'reject', kind: 'reject_once', name: 'Reject' }],
  } })
  if (ask === 'question') send({ id: 'question-1', method: 'elicitation/create', params: {
    sessionId, toolCallId: 'call-1', mode: 'form',
    requestedSchema: { type: 'object', properties: { answer: { type: 'string', title: 'Which check?' } } },
  } })
}

// The first turn starts a background command and ends; the second streams its reply while that command still runs.
function backgroundFromEarlierTurn({ msg, idx, send, ctx }) {
  const at = new Date().toISOString()
  const step = (s) => ctx.appendFileSync(ctx.transcriptPath, JSON.stringify({ created_at: at, ...s }) + '\n')
  const chunk = (text) => send({ method: 'session/update', params: { sessionId: msg.params.sessionId, update: { sessionUpdate: 'agent_message_chunk', content: { type: 'text', text } } } })
  if (idx === 0) {
    step({ step_index: 2, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: '<USER_REQUEST>\nstart the build\n</USER_REQUEST>' })
    step({ step_index: 3, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', tool_calls: [{ name: 'run_command', args: { CommandLine: 'make build' } }] })
    step({ step_index: 4, type: 'GENERIC', source: 'MODEL', status: 'RUNNING', content: `Created At: ${at}\nTool is running as a background task with task id: ${ctx.rawId}/task-4\nTask Description: build` })
    chunk('The build is running.')
    step({ step_index: 5, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'The build is running.' })
    return send({ id: msg.id, result: { stopReason: 'end_turn' } })
  }
  if (idx === 1) {
    step({ step_index: 6, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content: '<USER_REQUEST>\nanything else?\n</USER_REQUEST>' })
    chunk('Nothing else for now.')
    step({ step_index: 7, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content: 'Nothing else for now.' })
    return ctx.waitForRelease(() => send({ id: msg.id, result: { stopReason: 'end_turn' } }))
  }
  send({ id: msg.id, result: { stopReason: 'end_turn' } })
}

const input = (step_index, content = 'check') => ({ step_index, type: 'USER_INPUT', source: 'USER_EXPLICIT', status: 'DONE', content })
const reply = (step_index, content = REPLY) => ({ step_index, type: 'PLANNER_RESPONSE', source: 'MODEL', status: 'DONE', content })

async function startHeldPrompt(t, { chunk, ask, rewound, quietSettleMs = QUIET_MS } = {}) {
  const fx = await setupRuntime(t, {
    promptHandler: holdPrompt, scenario: { chunk, ask }, rewound,
    options: { bgWaitGraceMs: 5_000, quietSettleMs, promptInactivityMs: 0 },
  })
  const { node, row, calls, transcriptPath, completionPath } = fx
  if (ask) node.resolve = () => new Promise(() => {})
  await node.peer.call('session.watch', { session_id: SESSION, since_seq: 0 })
  // Drive the export poll and silence threshold after ACP has accepted the input and delivered any stream or ask.
  t.mock.timers.enable({ apis: ['setInterval'] })
  const now = Date.now
  let elapsed = 0
  t.mock.method(Date, 'now', () => now() + elapsed)
  const send = (text, steer = false) => node.peer.call('session.send', { session_id: SESSION, text, steer })
  await send('check')
  await until('ACP is holding the first prompt', () => calls().includes('session/prompt'))
  if (chunk) await until('runtime published the stream', () => node.last('session.delta')?.text === chunk)
  if (ask) {
    await until('open interaction', () => node.asked[0]?.kind === ask)
    await until('interaction is blocked', () => row()?.status === 'blocked')
  } else {
    await until('turn is working', () => row()?.status === 'working')
  }
  const firstRow = node.all('runtime.sessions').length - 1
  const statuses = () => node.all('runtime.sessions').slice(firstRow)
    .map(({ sessions }) => sessions.find((s) => s.session_id === SESSION)?.status)
    .filter((status, index, all) => status !== all[index - 1])
  const poll = (advanceMs) => {
    elapsed += advanceMs
    t.mock.timers.tick(POLL_MS)
  }
  const exportSteps = (...steps) => {
    const created_at = new Date().toISOString()
    appendFileSync(transcriptPath, steps.map((s) => JSON.stringify({ created_at, ...s })).join('\n') + '\n')
  }
  const exportReply = (step = reply(5)) => exportSteps(
    input(2),
    { step_index: 3, type: 'PLANNER_RESPONSE', status: 'DONE', tool_calls: [{ name: 'run_command', args: { CommandLine: 'make build' } }] },
    { step_index: 4, type: 'GENERIC', status: 'RUNNING', content: `Created At: ${new Date().toISOString()}\nTool is running as a background task with task id: ${RAW}/task-4\nTask Description: build` },
    step,
  )
  const receipt = () => readFileSync(completionPath, 'utf8').trim()
  const assertWaiting = (status = 'working') => {
    poll(QUIET_MS)
    assert.equal(receipt(), '', 'the candidate must not write a completion receipt')
    assert.equal(row()?.status, status)
    assert.deepEqual(statuses(), [status])
    assert.ok(!calls().includes('session/cancel'))
  }
  return { ...fx, send, statuses, poll, exportSteps, exportReply, receipt, assertWaiting }
}

const truncated = `${REPLY.slice(0, 12)}<truncated ${Buffer.byteLength(REPLY.slice(12, -12))} bytes>${REPLY.slice(-12)}`
for (const { name, chunk, exported = reply(5), quick = false } of [
  { name: 'complete stream', chunk: REPLY, quick: true },
  { name: 'no stream' },
  { name: 'partial stream', chunk: PREFIX },
  { name: 'complete stream and truncated export', chunk: REPLY, quick: true,
    exported: { ...reply(5, truncated), truncated_fields: ['content'] } },
]) test(`a held prompt with ${name} reaches done once`, { timeout: 15_000 }, async (t) => {
  const fx = await startHeldPrompt(t, { chunk, quietSettleMs: quick ? 0 : QUIET_MS })
  const beforeClose = fx.node.all('session.delta').length
  fx.exportReply(exported)
  fx.poll(quick ? 5_000 : QUIET_MS)
  const firstReceipt = fx.receipt()
  assert.ok(firstReceipt, 'the export poll wrote a completion receipt')
  const writtenAt = statSync(fx.completionPath, { bigint: true }).mtimeNs
  try {
    await until('settled row', () => fx.row()?.status === 'done')
  } catch {
    assert.equal(fx.row()?.status, 'done', 'a held prompt with a persisted receipt must project as done')
  }
  const turns = await fx.node.peer.call('session.items', { session_id: SESSION })
  if (!exported.truncated_fields) assert.equal(turns.items.at(-1)?.text, REPLY)
  assert.deepEqual(fx.row()?.background?.map((task) => task.id), [`${RAW}/task-4`])
  fx.poll(QUIET_MS)
  await fx.node.peer.call('session.items', { session_id: SESSION })
  assert.deepEqual(fx.statuses(), ['working', 'done'])
  assert.equal(fx.receipt(), firstReceipt)
  assert.equal(statSync(fx.completionPath, { bigint: true }).mtimeNs, writtenAt, 'one receipt write')
  if (chunk) assert.deepEqual(fx.node.all('session.delta').slice(beforeClose).map(({ text }) => text), [''])
  assert.ok(!fx.calls().includes('session/cancel'))
  if (chunk === PREFIX) {
    // With the native summary still behind, a fresh runtime needs the receipt to confirm the full export.
    await fx.restart()
    assert.equal(fx.row()?.status, 'done')
    assert.equal(fx.receipt(), firstReceipt)
  }
})

test('a newer steered input keeps the held prompt working until that input reaches the export', { timeout: 15_000 }, async (t) => {
  const fx = await startHeldPrompt(t, { chunk: REPLY })
  await fx.send('check again', true)
  await until('second prompt written to ACP', () => fx.calls().filter((method) => method === 'session/prompt').length === 2)
  fx.exportReply()
  fx.assertWaiting()
  fx.exportSteps(input(6, 'check again'), reply(7, 'Still running.'))
  fx.poll(QUIET_MS)
  await until('the new input and final reply settled', () => fx.row()?.status === 'done')
  assert.equal(fx.row()?.last_text, 'Still running.')
  assert.ok(!fx.calls().includes('session/cancel'))
})

test('a final reply from an abandoned export branch cannot settle the held prompt', { timeout: 15_000 }, async (t) => {
  const fx = await startHeldPrompt(t, { chunk: REPLY, rewound: true })
  assert.ok(readTranscript(fx.brainDir, true).branch, 'the prompt started on the replacement branch')
  writeFileSync(fx.transcriptPath, fx.initialExport)
  fx.exportReply()
  assert.equal(readTranscript(fx.brainDir, true).branch, '', 'the candidate came from the abandoned branch')
  fx.assertWaiting()
})

for (const ask of ['permission', 'question']) test(`an open ${ask} keeps a held prompt blocked`, { timeout: 15_000 }, async (t) => {
  const fx = await startHeldPrompt(t, { chunk: REPLY, ask })
  fx.exportReply()
  fx.assertWaiting('blocked')
})

test('new tool work after the candidate reply keeps the held prompt working', { timeout: 15_000 }, async (t) => {
  const fx = await startHeldPrompt(t, { chunk: REPLY })
  fx.exportReply()
  fx.exportSteps({ step_index: 6, type: 'PLANNER_RESPONSE', status: 'RUNNING', tool_calls: [{ name: 'run_command', args: { CommandLine: 'make test' } }] })
  fx.assertWaiting()
})

test('a background command left by an earlier turn lets the next turn settle within the background grace', { timeout: 20_000 }, async (t) => {
  const { node, row, release } = await setupRuntime(t, { promptHandler: backgroundFromEarlierTurn, options: { bgWaitGraceMs: 100 } })
  await node.peer.call('session.send', { session_id: SESSION, text: 'start the build' })
  await until('first turn over', () => row()?.status !== 'working' && row()?.last_text === 'The build is running.')
  await node.peer.call('session.send', { session_id: SESSION, text: 'anything else?' })
  await until('second turn running', () => row()?.status === 'working')
  // quietSettleMs is the default ten minutes: only the background-only settle can end this turn here.
  await until('second turn settled on the earlier background command', () => row()?.status === 'done', 5_000)
  assert.deepEqual(row()?.background?.map((task) => task.id), [`${RAW}/task-4`])
  release()
})
