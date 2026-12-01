import assert from 'node:assert/strict'
import { appendFile, mkdir, mkdtemp, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import test from 'node:test'
import { startFakeNode, until } from '../../runtime-sdk/testing/fake-node.js'
import { createCursorRuntime } from '../companion.mjs'

const id = '11111111-1111-4111-8111-111111111111'
const line = (role, text) => JSON.stringify({ role, message: { content: [{ type: 'text', text }] } }) + '\n'

test('publishes read-only history and delivers new turns through the runtime socket', { timeout: 10000 }, async t => {
  const root = await mkdtemp(join(tmpdir(), 'persona-cursor-runtime-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const chat = join(root, 'chats', 'workspace', id)
  const transcripts = join(root, 'projects', 'workspace', 'agent-transcripts')
  await mkdir(chat, { recursive: true })
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: root, hasConversation: true }))
  const transcript = join(transcripts, id + '.jsonl')
  await writeFile(transcript, line('user', 'hello from the CLI'))

  const node = await startFakeNode(t)
  const runtime = createCursorRuntime({ root, socketPath: node.path, pollMs: 25 })
  t.after(() => runtime.stop())
  await runtime.start()
  await node.ready
  assert.equal(node.hello.runtime, 'cursor-cli')
  assert.equal(node.hello.caps.start, false)
  assert.equal(node.hello.caps.send, false)

  const [row] = await until('session inventory', () => node.last('runtime.sessions')?.sessions)
  assert.equal(row.agent, 'cursor')
  assert.equal(row.title, 'hello from the CLI')
  const request = { session_id: row.session_id }
  const history = await node.peer.call('session.items', request)
  assert.equal(history.to_seq, 1)
  assert.deepEqual(history.items.map(item => item.text), ['hello from the CLI'])

  await node.peer.call('session.watch', { ...request, since_seq: 1, history: history.history })
  await appendFile(transcript, line('assistant', 'hello from Cursor'))
  const batch = await until('new reply', () => node.last('session.items'))
  assert.equal(batch.session_id, row.session_id)
  assert.equal(batch.from_seq, 1)
  assert.equal(batch.to_seq, 2)
  assert.equal(batch.history, history.history)
  assert.deepEqual(batch.items.map(item => item.text), ['hello from Cursor'])
})
