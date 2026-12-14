import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { DatabaseSync } from 'node:sqlite'
import { fileURLToPath } from 'node:url'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { toPersonaId } from '../lib/map.js'
import { createAgyRuntime } from '../lib/runtime.js'

// #29258: a coordinator parked in swarm_wait sends no ACP updates while its native Swarm workers run in the same
// agy acp process. The prompt watchdog must keep the wait (and keep the process) while a worker makes progress,
// and still end the wait and replace the process once nothing moves.

const FAKE = fileURLToPath(new URL('./fake-acp-cancel.mjs', import.meta.url))
const SESSION = '0c7d2c4e-5b1a-4f3e-9a6d-2f8b1c3d4e5f' // the coordinator the fake agent opens
const WORKER = '7a1e2b3c-4d5e-4f60-8a7b-9c0d1e2f3a4b'
const SLOW = 15_000
const INACTIVITY_MS = 400

async function swarmRuntime(t, onLog = () => {}) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-swarm-'))
  const record = join(dir, 'record.jsonl')
  writeFileSync(record, '')
  const received = () => readFileSync(record, 'utf8').split('\n').filter(Boolean).map((line) => JSON.parse(line))
  t.after(() => {
    for (const m of received()) {
      if (m.started) {
        try {
          process.kill(m.started, 'SIGKILL')
        } catch {}
      }
    }
    rmSync(dir, { recursive: true, force: true })
  })
  const agyBin = join(dir, 'agy')
  writeFileSync(agyBin, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' --record '${record}' "$@"\n`)
  chmodSync(agyBin, 0o755)
  const agyDir = join(dir, 'config')
  const swarmDir = join(agyDir, 'brain', SESSION, '.system_generated', 'swarm')
  mkdirSync(swarmDir, { recursive: true })
  // The roster agy's swarm writes under the coordinator (its board sidecar documents the shape).
  writeFileSync(join(swarmDir, 'members.json'), JSON.stringify({
    title: 'split the work',
    members: {
      lead: { conversation_id: SESSION, role: 'coordinator', wake_mode: 'mentions' },
      build: { conversation_id: WORKER, role: 'worker', wake_mode: 'mentions', killed: false },
    },
  }))
  const workerLogs = join(agyDir, 'brain', WORKER, '.system_generated', 'logs')
  mkdirSync(workerLogs, { recursive: true })
  const workerTranscript = join(workerLogs, 'transcript.jsonl')
  writeFileSync(workerTranscript, '')
  const old = new Date(Date.now() - 3_600_000)
  utimesSync(workerTranscript, old, old)

  const db = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
  db.exec('CREATE TABLE conversation_summaries (conversation_id TEXT PRIMARY KEY, status TEXT, not_fully_idle INTEGER, killed INTEGER, step_count INTEGER, title TEXT, workspace_uris TEXT, last_modified_time TEXT)')
  db.close()
  const workerStatus = (status) => {
    const conn = new DatabaseSync(join(agyDir, 'conversation_summaries.db'))
    try {
      conn.prepare('INSERT OR REPLACE INTO conversation_summaries VALUES (?, ?, 0, 0, 3, ?, ?, ?)')
        .run(WORKER, status, 'build', '[]', new Date().toISOString())
    } finally {
      conn.close()
    }
  }
  // The worker takes a step: agy appends to its transcript.
  const workerStep = () => {
    const now = new Date()
    utimesSync(workerTranscript, now, now)
  }

  const logs = []
  const n = await startFakeNode(t)
  n.resolve = () => new Promise(() => {})
  const runtime = createAgyRuntime({
    agyBin, agyDir, home: dir, socketPath: n.path, promptInactivityMs: INACTIVITY_MS, log: (line) => {
      logs.push(line)
      onLog(line)
    },
  })
  t.after(() => runtime.stop())
  runtime.start()
  await n.ready
  const start = async () => {
    const { session } = await n.peer.call('session.start', { cwd: dir, prompt: 'ignore-cancel' })
    assert.equal(session.session_id, toPersonaId(SESSION))
    return session.session_id
  }
  const row = (pid) => n.last('runtime.sessions')?.sessions.find((s) => s.session_id === pid)
  const has = (text) => logs.filter((line) => line.includes(text)).length
  return { n, received, start, row, has, workerStatus, workerStep }
}

test('a swarm worker still taking steps keeps a quiet coordinator prompt and its agy acp process', async (t) => {
  const { received, start, row, has, workerStatus, workerStep } = await swarmRuntime(t)
  workerStatus('CASCADE_RUN_STATUS_RUNNING')
  workerStep()
  const steps = setInterval(workerStep, 50)
  t.after(() => clearInterval(steps))
  const pid = await start()
  await until('the watchdog kept the wait for the working swarm worker three times',
    () => has('keeping the wait') >= 3, SLOW)
  assert.equal(has('prompt inactive for'), 0, 'the coordinator wait must not end while its worker works')
  assert.equal(has('replacing the process'), 0, 'the shared agy acp process must not be replaced')
  assert.equal(row(pid)?.turn_error, undefined)

  // The worker finishes and goes quiet: nothing moves any more, so the original timeout and replacement apply.
  clearInterval(steps)
  workerStatus('CASCADE_RUN_STATUS_IDLE')
  await until('the quiet prompt ends after the worker finished', () => row(pid)?.turn_error?.includes('prompt inactive'), SLOW)
  await until('the stalled process is replaced', () => has('replacing the process') > 0, SLOW)
  assert.equal(received().filter((m) => m.method === 'session/cancel').length, 0)
})

test('a worker summary stuck running with no new steps does not hold a stalled prompt', async (t) => {
  // An agy process that exited mid-run leaves the worker's summary row RUNNING (#29258's zombie rows); with no
  // write to the worker's files within the watchdog window it is no progress.
  const { start, row, has, workerStatus } = await swarmRuntime(t)
  workerStatus('CASCADE_RUN_STATUS_RUNNING')
  const pid = await start()
  await until('the quiet prompt ends', () => row(pid)?.turn_error?.includes('prompt inactive'), SLOW)
  await until('the stalled process is replaced', () => has('replacing the process') > 0, SLOW)
  assert.equal(has('keeping the wait'), 0)
})

test('an idle swarm worker does not hold a stalled prompt even right after its last step', async (t) => {
  const { start, row, has, workerStatus, workerStep } = await swarmRuntime(t)
  workerStatus('CASCADE_RUN_STATUS_IDLE')
  const steps = setInterval(workerStep, 50)
  t.after(() => clearInterval(steps))
  const pid = await start()
  await until('the quiet prompt ends', () => row(pid)?.turn_error?.includes('prompt inactive'), SLOW)
  await until('the stalled process is replaced', () => has('replacing the process') > 0, SLOW)
  assert.equal(has('keeping the wait'), 0)
})

test('a stalled prompt keeps its agy acp process while a swarm worker in it still takes steps', async (t) => {
  // replaceStalledAcp runs after a prompt ended inactive and again before the next call on that process: a worker
  // that started taking steps meanwhile must keep the process.
  let swarm
  let steps
  t.after(() => clearInterval(steps))
  swarm = await swarmRuntime(t, (line) => {
    if (!line.includes('prompt inactive for') || steps) return
    swarm.workerStatus('CASCADE_RUN_STATUS_RUNNING')
    swarm.workerStep()
    steps = setInterval(swarm.workerStep, 50)
  })
  const { n, received, start, row, has } = swarm
  const pid = await start()
  await until('the quiet prompt ends', () => row(pid)?.turn_error?.includes('prompt inactive'), SLOW)
  await n.peer.call('session.send', { session_id: pid, text: 'reply' })
  await until('the next prompt completes', () => row(pid)?.last_text === 'Finished.', SLOW)
  assert.equal(received().filter((m) => m.started).length, 1, 'the working swarm worker keeps its agy acp process')
  assert.equal(has('replacing the process'), 0)
})
