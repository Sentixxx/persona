import assert from 'node:assert/strict'
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { protectBrainDir, readTranscript, readTranscriptAsync, touchTranscriptRevision, transcriptCacheStats } from '../lib/map.js'

function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), 'agy-version-cache-'))
  t.after(() => rmSync(root, { recursive: true, force: true }))
  // Settle file metadata without waiting for each newly written export.
  const now = Date.now() + 60_000
  t.mock.method(Date, 'now', () => now)
  const brain = name => join(root, name)
  const file = name => join(brain(name), '.system_generated', 'logs', 'transcript.jsonl')
  const write = (name, content = name) => {
    mkdirSync(join(brain(name), '.system_generated', 'logs'), { recursive: true })
    writeFileSync(file(name), JSON.stringify({ type: 'USER_INPUT', source: 'USER_EXPLICIT', step_index: 0, content }) + '\n')
  }
  return { brain, file, write }
}

test('missing transcript versions stay bounded and retain recently read generations', async (t) => {
  const f = fixture(t)
  const hot = readTranscript(f.brain('hot-missing'))
  let oldest
  for (let i = 0; i < 600; i++) {
    const result = i % 2 ? await readTranscriptAsync(f.brain(`missing-${i}`)) : readTranscript(f.brain(`missing-${i}`))
    if (i === 0) oldest = result
    assert.equal(readTranscript(f.brain('hot-missing')).updateVersion, hot.updateVersion)
  }
  const stats = transcriptCacheStats()
  assert.ok(stats.missingVersions <= 256, `missing paths retained: ${stats.missingVersions}`)
  assert.equal((await readTranscriptAsync(f.brain('hot-missing'))).updateVersion, hot.updateVersion)
  assert.ok(readTranscript(f.brain('missing-0')).updateVersion > oldest.updateVersion, 'an evicted miss must be read afresh')

  f.write('hot-missing')
  const created = await readTranscriptAsync(f.brain('hot-missing'))
  assert.equal(created.steps[0].content, 'hot-missing')
  assert.ok(created.updateVersion > hot.updateVersion)
  rmSync(f.file('hot-missing'))
  const deleted = readTranscript(f.brain('hot-missing'))
  assert.notEqual(deleted.generation, '', 'deletion must invalidate the previously observed content')
  assert.ok(deleted.updateVersion > created.updateVersion)
  assert.equal((await readTranscriptAsync(f.brain('hot-missing'))).generation, deleted.generation)
})

for (const [name, read] of [['sync', readTranscript], ['async', readTranscriptAsync]]) {
  test(`observed deletion identity survives unrelated missing-path pressure (${name})`, async (t) => {
    const f = fixture(t)
    f.write('deleted')
    const content = await read(f.brain('deleted'))
    rmSync(f.file('deleted'))
    const deleted = await read(f.brain('deleted'))
    assert.notEqual(deleted.generation, '')
    assert.ok(deleted.updateVersion > content.updateVersion)
    for (let i = 0; i < 600; i++) await read(f.brain(`unobserved-${i}`))
    const repeated = await read(f.brain('deleted'))
    assert.equal(repeated.generation, deleted.generation)
    assert.equal(repeated.updateVersion, deleted.updateVersion)
    assert.ok(transcriptCacheStats().missingVersions <= 256, 'deletion identities must share the bounded cache')
  })
}

test('content versions follow both cache evictions without dropping a protected export guard', async (t) => {
  const f = fixture(t)
  f.write('protected')
  protectBrainDir(f.brain('protected'), true)
  t.after(() => protectBrainDir(f.brain('protected'), false))
  const hot = readTranscript(f.brain('protected'))
  for (let i = 0; i < 600; i++) {
    const name = `content-${i}`
    f.write(name)
    if (i % 2) await readTranscriptAsync(f.brain(name))
    else readTranscript(f.brain(name))
  }
  const stats = transcriptCacheStats()
  assert.ok(stats.contentVersions <= stats.transcripts + stats.revisions, `content paths retained: ${stats.contentVersions}`)
  assert.ok(stats.contentVersions <= 128 + 256, 'version records must remain within the existing cache bounds')
  assert.equal(readTranscript(f.brain('protected')), hot, 'revision churn must not evict a protected parsed export')

  // Its revision has aged out, but its resident transcript must retain the nonempty-content guard.
  writeFileSync(f.file('protected'), '')
  const empty = await readTranscriptAsync(f.brain('protected'))
  assert.deepEqual(empty.steps, [])
  assert.notEqual(readTranscript(f.brain('protected')), empty, 'a transient empty export must not replace observed content in the cache')
  f.write('protected', 'restored')
  assert.equal(readTranscript(f.brain('protected')).steps[0].content, 'restored')
})


test('restoring an evicted revision also restores its nonempty-content guard', async (t) => {
  const f = fixture(t)
  f.write('restorable')
  readTranscript(f.brain('restorable'))
  const saved = touchTranscriptRevision(f.file('restorable'))
  for (let i = 0; i < 600; i++) {
    const name = `rotation-${i}`
    f.write(name)
    readTranscript(f.brain(name))
  }
  assert.equal(touchTranscriptRevision(f.file('restorable')), null, 'both caches must have evicted the old export')
  touchTranscriptRevision(f.file('restorable'), saved)
  writeFileSync(f.file('restorable'), '')
  const empty = await readTranscriptAsync(f.brain('restorable'))
  assert.deepEqual(empty.steps, [])
  assert.notEqual(readTranscript(f.brain('restorable')), empty, 'a restored revision must keep transient empty reads out of the cache')
})
