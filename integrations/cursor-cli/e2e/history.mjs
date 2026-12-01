// PERSONAD=<personad binary> node integrations/cursor-cli/e2e/history.mjs
import assert from 'node:assert/strict'
import { appendFile, mkdir, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { startNode, until } from '../../runtime-sdk/testing/node-harness.mjs'
import { createCursorRuntime } from '../companion.mjs'

const personad = process.env.PERSONAD
if (!personad) throw new Error('Set PERSONAD to a personad binary')

const id = '11111111-1111-4111-8111-111111111111'
const line = (role, text) => JSON.stringify({ role, message: { content: [{ type: 'text', text }] } }) + '\n'
const node = await startNode({ personad })
const root = join(node.home, '.cursor')
const runtime = createCursorRuntime({ root, socketPath: node.runtimeSocket, pollMs: 50 })
try {
  const chat = join(root, 'chats', 'workspace', id)
  const transcripts = join(root, 'projects', 'workspace', 'agent-transcripts')
  await mkdir(chat, { recursive: true })
  await mkdir(transcripts, { recursive: true })
  await writeFile(join(chat, 'store.db'), '')
  await writeFile(join(chat, 'meta.json'), JSON.stringify({ cwd: node.home, hasConversation: true }))
  const transcript = join(transcripts, id + '.jsonl')
  await writeFile(transcript, line('user', 'hello from the CLI'))
  await runtime.start()

  const sessionId = 'cursor-cli-' + id
  const list = async () => (await node.call('sessions.list')).sessions ?? []
  const row = await until('Cursor CLI session', async () => (await list()).find(session => session.session_id === sessionId), 20_000)
  assert.equal(row.agent, 'cursor')
  assert.equal(row.title, 'hello from the CLI')
  assert.equal(row.source_kind, 'runtime')
  assert.equal(row.source_instance_id, 'cursor-cli')
  assert.ok(!row.pane_id)
  assert.ok(!row.capabilities?.send && !row.capabilities?.terminal)

  const request = { session_id: sessionId }
  const history = await node.call('session.items', request)
  assert.equal(history.to_seq, 1)
  assert.deepEqual(history.items.map(item => item.text), ['hello from the CLI'])
  await node.call('session.watch', { ...request, since_seq: 1, history: history.history })
  await appendFile(transcript, line('assistant', 'hello from Cursor'))
  await until('appended Cursor CLI reply', () => node.items(sessionId).some(item => item.text === 'hello from Cursor'))
  const batch = node.batches(sessionId).at(-1)
  assert.equal(batch.from_seq, 1)
  assert.equal(batch.to_seq, 2)
  assert.equal(batch.history, history.history)
  await assert.rejects(node.call('session.keys', { ...request, keys: ['enter'] }), /unsupported/)

  runtime.stop()
  await until('runtime session removed', async () => !(await list()).some(session => session.session_id === sessionId))
  console.log('Cursor CLI history through personad: PASS')
} finally {
  runtime.stop()
  await node.stopAndWait()
}
