import assert from 'node:assert/strict'
import { test } from 'node:test'
import { performance } from 'node:perf_hooks'
import {
  boundedOption,
  createColdStartGate,
  estimateSharedAcpMax,
  readAvailableMemoryBytes,
  resolveSharedAcpMax,
  waitForColdStart,
} from '../lib/start-gate.js'

const GiB = 1024 * 1024 * 1024

test('configuration preserves defaults and bounds memory and wait overrides', () => {
  assert.equal(boundedOption(undefined, 25 * 60000, 86400000), 1500000)
  assert.equal(boundedOption(undefined, 4, 64), 4)
  assert.equal(boundedOption(undefined, 12000, 15000), 12000)
  for (const v of [-1, 'bad', Infinity, NaN]) assert.equal(boundedOption(v, 4, 64), 4)
  assert.equal(boundedOption('0', 4, 64), 0)
  assert.equal(boundedOption('999', 4, 64), 64)
  assert.equal(boundedOption('999999', 12000, 15000), 15000)
})

test('estimateSharedAcpMax scales with available memory, clamps to 1..64, and falls back to 4', () => {
  assert.equal(estimateSharedAcpMax(NaN), 4)
  assert.equal(estimateSharedAcpMax(0), 4)
  assert.equal(estimateSharedAcpMax(-100), 4)
  assert.equal(estimateSharedAcpMax(512 * 1024 * 1024), 1)
  assert.equal(estimateSharedAcpMax(2 * GiB), 1)
  assert.equal(estimateSharedAcpMax(8 * GiB), 4)
  assert.equal(estimateSharedAcpMax(16 * GiB), 8)
  assert.equal(estimateSharedAcpMax(64 * GiB), 32)
  assert.equal(estimateSharedAcpMax(256 * GiB), 64)
})

test('readAvailableMemoryBytes honors Linux MemAvailable, cgroup v2/v1 caps, Windows freemem, and macOS totalmem', () => {
  const meminfo = (availKiB) => `MemTotal:       67108864 kB\nMemFree:        1048576 kB\nMemAvailable:   ${availKiB} kB\n`
  const fakeRead = (files) => (path) => {
    if (Object.hasOwn(files, path)) return files[path]
    throw Object.assign(new Error('ENOENT'), { code: 'ENOENT' })
  }
  assert.equal(
    readAvailableMemoryBytes({
      platform: 'linux',
      readFileSync: fakeRead({ '/proc/meminfo': meminfo(32 * 1024 * 1024) }),
      totalmem: () => 64 * GiB,
    }),
    32 * GiB,
  )
  assert.equal(
    readAvailableMemoryBytes({
      platform: 'linux',
      readFileSync: fakeRead({
        '/proc/meminfo': meminfo(32 * 1024 * 1024),
        '/sys/fs/cgroup/memory.max': String(12 * GiB),
        '/sys/fs/cgroup/memory.current': String(2 * GiB),
      }),
      totalmem: () => 64 * GiB,
    }),
    10 * GiB,
  )
  assert.equal(
    readAvailableMemoryBytes({
      platform: 'linux',
      readFileSync: fakeRead({
        '/proc/meminfo': meminfo(32 * 1024 * 1024),
        '/sys/fs/cgroup/memory/memory.limit_in_bytes': String(16 * GiB),
        '/sys/fs/cgroup/memory/memory.usage_in_bytes': String(4 * GiB),
      }),
      totalmem: () => 64 * GiB,
    }),
    12 * GiB,
  )
  assert.equal(
    readAvailableMemoryBytes({ platform: 'win32', freemem: () => 24 * GiB, totalmem: () => 64 * GiB }),
    24 * GiB,
  )
  assert.equal(
    readAvailableMemoryBytes({ platform: 'darwin', freemem: () => 512 * 1024 * 1024, totalmem: () => 32 * GiB }),
    32 * GiB,
  )
})

test('resolveSharedAcpMax prioritizes explicit option and env override over memory estimation while clamping 1..64', () => {
  assert.deepEqual(resolveSharedAcpMax({ availableBytes: 64 * GiB }), { limit: 32, source: 'memory', availableBytes: 64 * GiB })
  assert.deepEqual(resolveSharedAcpMax({ env: '12', availableBytes: 64 * GiB }), { limit: 12, source: 'env', availableBytes: NaN })
  assert.deepEqual(resolveSharedAcpMax({ option: 6, env: '12', availableBytes: 64 * GiB }), { limit: 6, source: 'option', availableBytes: NaN })
  assert.deepEqual(resolveSharedAcpMax({ env: '0', availableBytes: 64 * GiB }), { limit: 1, source: 'env', availableBytes: NaN })
  assert.deepEqual(resolveSharedAcpMax({ env: '999', availableBytes: 64 * GiB }), { limit: 64, source: 'env', availableBytes: NaN })
  assert.deepEqual(resolveSharedAcpMax({ env: 'invalid', availableBytes: 16 * GiB }), { limit: 8, source: 'memory', availableBytes: 16 * GiB })
  assert.deepEqual(resolveSharedAcpMax({ availableBytes: NaN }), { limit: 4, source: 'fallback', availableBytes: NaN })
})

test('deadline clamps the last poll instead of adding another full polling interval', async () => {
  const logs = []
  const since = performance.now()
  await waitForColdStart({ busy: () => true, signal: new AbortController().signal, maxMs: 60, pollMs: 500, log: m => logs.push(m) })
  const elapsed = performance.now() - since
  assert.ok(elapsed >= 55 && elapsed < 400, `elapsed=${elapsed}`)
  assert.match(logs.at(-1), /timeout/)
})

test('an idle directory starts immediately and has no wait log', async () => {
  const logs = []
  await waitForColdStart({ busy: () => false, signal: new AbortController().signal, log: m => logs.push(m) })
  assert.deepEqual(logs, [])
})

test('cold-start gate skips repeated full-window waits during sustained activity and resets once idle', async () => {
  const gate = createColdStartGate({ cooldownMs: 5_000 })
  const logs = []
  let busy = true

  const firstStart = performance.now()
  const firstOutcome = await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 60, pollMs: 15, log: (m) => logs.push(m) })
  assert.equal(firstOutcome, 'timeout')
  assert.ok(performance.now() - firstStart >= 55)

  const secondStart = performance.now()
  const secondOutcome = await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 200, pollMs: 15, log: (m) => logs.push(m) })
  assert.equal(secondOutcome, 'skipped_sustained')
  assert.ok(performance.now() - secondStart < 40, 'second start burned courtesy window during sustained busy')
  assert.match(logs.at(-1), /skipped_sustained/)

  // Once work settles idle, the gate resets and honors the courtesy window again.
  busy = false
  assert.equal(await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 60, pollMs: 15 }), 'idle')
  busy = true
  const afterIdleStart = performance.now()
  assert.equal(await gate.wait({ busy: () => busy, signal: new AbortController().signal, maxMs: 60, pollMs: 15 }), 'timeout')
  assert.ok(performance.now() - afterIdleStart >= 55)
})
