import assert from 'node:assert/strict'
import { appendFileSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { AgyAcpClient } from '../lib/acp.js'

function connectedClient(t, opts = {}) {
  const client = new AgyAcpClient(opts)
  const child = { pid: 4242, stdin: { writable: true } }
  const sent = []
  client.proc = child
  client.ready = true
  client.ensureStarted = async () => {}
  client._send = (frame) => sent.push(frame)
  t.after(() => client._forget(child, new Error('test cleanup')))
  return { client, child, sent }
}

const PRELOAD_WARN = "Failed to preload the session's MCP servers: context deadline exceeded\n"
const MCP_SERVERS = [{ name: 'persona', command: 'node', args: ['mcp.mjs'], env: [] }]

function preloadClient(t, config = {}, opts = {}) {
  const fixture = connectedClient(t, opts)
  const { client, child, sent } = fixture
  const dir = mkdtempSync(join(tmpdir(), 'agy-preload-direct-'))
  const file = join(dir, 'native.log')
  writeFileSync(file, '')
  client.nativeLogs.set(child, { directory: dir, file })
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  let resumes = 0
  client._send = (frame) => {
    sent.push(frame)
    let result = {}
    if (frame.method === 'session/new') {
      if (config.warnOnNew) appendFileSync(file, PRELOAD_WARN)
      result = { sessionId: 'created-session', models: { availableModels: [{ id: 'new-model' }] } }
    } else if (frame.method === 'session/resume') {
      resumes++
      config.onResume?.()
      if (config.holdResume) return
      if (resumes <= (config.warnOnResumeCount || 0)) appendFileSync(file, PRELOAD_WARN)
      result = { models: { availableModels: [{ id: `resume-model-${resumes}` }] } }
    }
    queueMicrotask(() => client._onMessage({ id: frame.id, result }, child))
  }
  return { ...fixture, dir, file }
}

for (const origin of ['new', 'resume']) {
  const load = (client, dir, opts = {}) => origin === 'new'
    ? client.newSession({ cwd: dir, mcpServers: MCP_SERVERS, additionalDirectories: [dir] }, opts)
    : client.ensureSessionLoaded('created-session', dir, MCP_SERVERS, [dir], opts)

  test(`session/${origin} recovers MCP preload before caching the confirmed key`, async (t) => {
    const { client, dir, sent } = preloadClient(t, {
      warnOnNew: origin === 'new', warnOnResumeCount: origin === 'resume' ? 1 : 0,
    })
    client.loadedSessions.set('created-session', {
      mcpKey: 'old-tools', appliedModel: 'old-model', appliedMode: 'plan', appliedEffort: 'high', appliedOrch: true,
    })
    const result = await load(client, dir)
    if (origin === 'new') assert.equal(result.sessionId, 'created-session', 'recovery must preserve the creation result')
    const resumes = sent.filter((frame) => frame.method === 'session/resume')
    assert.equal(resumes.length, origin === 'new' ? 1 : 2)
    assert.equal(resumes.at(-1).params.sessionId, 'created-session')
    assert.deepEqual(resumes.at(-1).params.mcpServers, MCP_SERVERS)
    assert.deepEqual(resumes.at(-1).params.additionalDirectories, [dir])
    assert.equal(client.availableModels[0].id, `resume-model-${resumes.length}`)
    const loaded = client.loadedSessions.get('created-session')
    assert.equal(loaded.mcpKey, JSON.stringify(MCP_SERVERS))
    for (const key of ['appliedModel', 'appliedMode', 'appliedEffort', 'appliedOrch']) assert.equal(loaded[key], undefined)
    const calls = sent.length
    await client.ensureSessionLoaded('created-session', dir, MCP_SERVERS, [dir])
    assert.equal(sent.length, calls, 'confirmed MCP load should satisfy subsequent loads')
  })

  test(`session/${origin} leaves exhausted MCP loads unconfirmed so the next turn retries`, async (t) => {
    const config = { warnOnNew: true, warnOnResumeCount: 10 }
    const { client, dir, sent } = preloadClient(t, config, { mcpPreloadRetryLimit: 1 })
    await assert.rejects(load(client, dir), { code: 'agy_mcp_unavailable' })
    assert.equal(sent.length, 2, 'initial load and exactly one recovery retry')
    assert.notEqual(client.loadedSessions.get('created-session')?.mcpKey, JSON.stringify(MCP_SERVERS))
    config.warnOnResumeCount = 0
    await client.ensureSessionLoaded('created-session', dir, MCP_SERVERS, [dir])
    assert.equal(sent.length, 3, 'an unconfirmed key must allow a fresh resume')
    assert.equal(client.loadedSessions.get('created-session').mcpKey, JSON.stringify(MCP_SERVERS))
  })

  test(`session/${origin} ignores MCP timeout warnings from earlier calls`, async (t) => {
    const { client, dir, file, sent } = preloadClient(t)
    appendFileSync(file, PRELOAD_WARN)
    await load(client, dir)
    assert.equal(sent.length, 1)
    assert.equal(client.loadedSessions.get('created-session').mcpKey, JSON.stringify(MCP_SERVERS))
  })
}

test('aborting newSession during MCP recovery clears the pending resume and rolls back exactly once', async (t) => {
  let resumeStarted
  const dispatched = new Promise((resolve) => { resumeStarted = resolve })
  const { client, dir, child, sent } = preloadClient(t, { warnOnNew: true, holdResume: true, onResume: resumeStarted })
  const controller = new AbortController()
  const rollbacks = []
  const creating = client.newSession({ cwd: dir, mcpServers: MCP_SERVERS }, {
    signal: controller.signal, onLateSession: (id) => rollbacks.push(id),
  })
  await dispatched
  assert.equal(client.pending.size, 1)
  const reason = new Error('cancelled during recovery')
  const rejected = assert.rejects(creating, (error) => error === reason)
  controller.abort(reason)
  await rejected
  assert.deepEqual(rollbacks, ['created-session'])
  assert.equal(client.pending.size, 0)
  assert.equal(client.loadedSessions.has('created-session'), false)
  // A reply already in flight must not resurrect the cache or repeat rollback.
  client._onMessage({ id: sent.at(-1).id, result: {} }, child)
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(rollbacks, ['created-session'])
  assert.equal(client.loadedSessions.has('created-session'), false)
})

test('aborting newSession before its reply retains the late session ID for rollback', async (t) => {
  const { client, child, sent } = connectedClient(t)
  const controller = new AbortController()
  const rollbacks = []
  const creating = client.newSession({ cwd: tmpdir() }, {
    signal: controller.signal, onLateSession: (id) => rollbacks.push(id),
  })
  await new Promise((resolve) => setImmediate(resolve))
  const reason = new Error('cancelled before creation reply')
  const rejected = assert.rejects(creating, (error) => error === reason)
  controller.abort(reason)
  await rejected
  assert.equal(client.pending.size, 1, 'session/new must retain its late reply waiter')
  assert.deepEqual(rollbacks, [])
  client._onMessage({ id: sent[0].id, result: { sessionId: 'late-session' } }, child)
  await new Promise((resolve) => setImmediate(resolve))
  assert.deepEqual(rollbacks, ['late-session'])
  assert.equal(client.pending.size, 0)
  assert.equal(client.loadedSessions.has('late-session'), false)
})

for (const [method, configure] of [
  ['session/set_model', (client, signal) => client.setModel('session', 'model', 60_000, { signal })],
  ['session/set_mode', (client, signal) => client.setMode('session', 'default', 60_000, { signal })],
  ['session/set_config_option', (client, signal) => client.setConfigOption('session', 'effort', 0, { signal })],
]) {
  test(`${method} aborts a pending configuration call with its caller`, { timeout: 1000 }, async (t) => {
    const { client, sent } = connectedClient(t)
    const controller = new AbortController()
    const configuring = configure(client, controller.signal)
    // Let call() finish its startup check and register the real _rawCall wait.
    await new Promise((resolve) => setImmediate(resolve))
    assert.equal(sent.length, 1)
    assert.equal(sent[0].method, method)
    assert.equal(client.pending.size, 1)
    const reason = new Error('start cancelled')
    const rejected = assert.rejects(configuring, (error) => error === reason)
    controller.abort(reason)
    await rejected
    assert.equal(client.pending.size, 0, 'cancelled configuration must leave no response waiter')
  })
}

test('closeSession noSpawn never enters startup after the worker is gone', async () => {
  const client = new AgyAcpClient()
  let starts = 0
  client.ensureStarted = async () => { starts++; throw new Error('must not spawn') }
  client.loadedSessions.set('session', { mcpKey: 'cached' })
  assert.deepEqual(await client.closeSession('session', { noSpawn: true }), {})
  assert.equal(starts, 0)
  assert.equal(client.loadedSessions.has('session'), false)
})

test('closeSession noSpawn closes the live worker directly without startup or auth replay', async (t) => {
  const { client, child, sent } = connectedClient(t)
  let starts = 0
  client.ensureStarted = async () => { starts++; throw new Error('must not enter call()') }
  const closing = client.closeSession('session', { noSpawn: true })
  assert.equal(sent.length, 1)
  assert.equal(sent[0].method, 'session/close')
  client._onMessage({ id: sent[0].id, result: { closed: true } }, child)
  assert.deepEqual(await closing, { closed: true })
  assert.equal(starts, 0)
})

test('closeSession noSpawn cannot restart a worker that exits before the close reply', async (t) => {
  const { client, child, sent } = connectedClient(t)
  let starts = 0
  client.ensureStarted = async () => { starts++; throw new Error('must not spawn') }
  const closing = client.closeSession('session', { noSpawn: true })
  assert.equal(sent.length, 1)
  client._forget(child, new Error('worker exited'))
  assert.deepEqual(await closing, {})
  assert.equal(client.proc, null)
  assert.equal(starts, 0)
})

test('closeSession still propagates authentication recovery failures', async () => {
  for (const noSpawn of [false, true]) {
    const client = new AgyAcpClient()
    client.proc = {}
    const failure = Object.assign(new Error('auth failed'), { authRecovery: 'failed' })
    client.call = client._rawCall = async () => { throw failure }
    await assert.rejects(client.closeSession('session', { noSpawn }), (error) => error === failure)
  }
})


test('late session/new response after timeout still rolls back the orphan session', async (t) => {
  const { client, child, sent } = connectedClient(t)
  const rolledBack = []
  const creating = client.newSession({ cwd: '/tmp' }, { timeoutMs: 5, onLateSession: id => rolledBack.push(id) })
  await assert.rejects(creating, /timed out/)
  assert.equal(sent.length, 1)
  client._onMessage({ id: sent[0].id, result: { sessionId: 'late-native-session' } }, child)
  assert.deepEqual(rolledBack, ['late-native-session'])
  assert.equal(client.loadedSessions.has('late-native-session'), false)
  assert.equal(client.late.size, 0)
})
