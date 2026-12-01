import assert from 'node:assert/strict'
import { appendFile, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { cursorStore } from '../store.mjs'

const cli = '11111111-1111-4111-8111-111111111111'
const editor = '22222222-2222-4222-8222-222222222222'
const line = (role, text) => JSON.stringify({ role, message: { content: [{ type: 'text', text }] } })

test('discovers only CLI sessions and reads new records without moving old IDs', async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-test-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const store = cursorStore(root)
  await store.refresh()
  assert.deepEqual(store.rows(), [])

  const chat = join(root, 'chats', 'workspace', cli)
  await mkdir(chat, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true, createdAtMs: 1000 }))

  const transcripts = join(root, 'projects', 'project', 'agent-transcripts')
  await mkdir(join(transcripts, cli), { recursive: true })
  await writeFile(join(transcripts, editor + '.jsonl'), line('user', 'editor only') + '\n')
  const file = join(transcripts, cli, cli + '.jsonl')
  await writeFile(file, line('user', 'CLI prompt') + '\n')
  assert.equal(await store.refresh(), true)
  const [row] = store.rows()
  assert.equal(store.rows().length, 1)
  assert.equal(row.title, 'CLI prompt')
  assert.equal(row.cwd, root)
  assert.equal(row.status, 'unknown')
  assert.ok(Number.isSafeInteger(row.rev))
  const params = { session_id: row.session_id, limit: 10 }
  const initial = await store.items(params)
  assert.equal(initial.to_seq, 1)
  assert.deepEqual(initial.items.map(item => item.text), ['CLI prompt'])

  await appendFile(file, line('assistant', 'completed answer'))
  assert.equal(await store.refresh(), true)
  assert.equal((await store.items(params)).to_seq, 1)
  await appendFile(file, '\n')
  await store.refresh()
  const delta = await store.items({ ...params, after_seq: 1 })
  assert.equal(delta.history, initial.history)
  assert.equal(delta.from_seq, 1)
  assert.equal(delta.to_seq, 2)
  assert.deepEqual(delta.items.map(item => item.text), ['completed answer'])

  await writeFile(file, line('user', 'replacement') + '\n')
  await store.refresh()
  const replaced = await store.items(params)
  assert.notEqual(replaced.history, initial.history)
  assert.equal(replaced.to_seq, 1)
  assert.deepEqual(replaced.items.map(item => item.text), ['replacement'])

  await rm(file)
  assert.equal(await store.refresh(), true)
  assert.equal(store.rows().length, 0)
  await assert.rejects(store.items(params), { code: 'not_found' })
})
