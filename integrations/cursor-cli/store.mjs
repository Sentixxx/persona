import { createHash } from 'node:crypto'
import { constants } from 'node:fs'
import { lstat, open, readdir } from 'node:fs/promises'
import { isAbsolute, join } from 'node:path'
import { RpcError, page, snippet } from '../runtime-sdk/index.js'

const uuid = /^[0-9a-f]{8}-(?:[0-9a-f]{4}-){3}[0-9a-f]{12}$/i
const idPrefix = 'cursor-cli-'
const maxTranscriptBytes = 16 * 1024 * 1024
const titleBytes = 32 * 1024

async function entries(path) {
  try {
    if (!(await lstat(path)).isDirectory()) return []
    return await readdir(path, { withFileTypes: true })
  } catch (err) {
    if (err.code === 'ENOENT' || err.code === 'ENOTDIR') return []
    throw err
  }
}

async function directories(path) {
  return (await entries(path)).filter(entry => entry.isDirectory()).map(entry => entry.name)
}

async function regularFile(path) {
  try {
    const stats = await lstat(path)
    return stats.isFile() ? stats : null
  } catch (err) {
    if (err.code === 'ENOENT' || err.code === 'ENOTDIR') return null
    throw err
  }
}

async function openFile(path) {
  try {
    return await open(path, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0) | (constants.O_NONBLOCK ?? 0))
  } catch (err) {
    if (['ENOENT', 'ENOTDIR', 'ELOOP'].includes(err.code)) return null
    throw err
  }
}

async function metadata(path) {
  const size = (await regularFile(path))?.size
  if (!size || size > 8192) return null
  const file = await openFile(path)
  if (!file) return null
  try {
    const buffer = Buffer.alloc(size)
    const { bytesRead } = await file.read(buffer, 0, size, 0)
    return JSON.parse(buffer.subarray(0, bytesRead).toString('utf8'))
  } catch (error) {
    if (error instanceof SyntaxError) return null // Cursor may be replacing this file.
    throw error
  } finally {
    await file.close()
  }
}

// Invalid or incomplete records can occur while Cursor is writing.
function parseLine(line) {
  try {
    return JSON.parse(line)
  } catch (error) {
    if (error instanceof SyntaxError) return null
    throw error
  }
}

function textParts(record) {
  const content = record?.message?.content
  if (!Array.isArray(content)) return []
  return content.filter(part => part?.type === 'text' && typeof part.text === 'string' && part.text.trim())
}

async function transcriptTitle(path) {
  const file = await openFile(path)
  if (!file) return null
  try {
    const buffer = Buffer.alloc(titleBytes)
    const { bytesRead } = await file.read(buffer, 0, buffer.length, 0)
    let text = buffer.subarray(0, bytesRead).toString('utf8')
    text = text.slice(0, text.lastIndexOf('\n') + 1)
    for (const line of text.split('\n')) {
      const record = parseLine(line)
      if (record?.role !== 'user') continue
      const first = textParts(record)[0]?.text
      if (first) return snippet(first.replace(/^\s*<user_query>\s*|\s*<\/user_query>\s*$/g, ''))
    }
  } finally {
    await file.close()
  }
  return 'Cursor CLI'
}

function revision(stat) {
  return [stat.dev, stat.ino, stat.size, stat.mtimeMs, stat.ctimeMs].join(':')
}

function hash(bytes) {
  return createHash('sha256').update(bytes).digest('hex')
}

async function snapshot(entry, previous) {
  const file = await openFile(entry.path)
  if (!file) throw new RpcError('Cursor CLI transcript not found', 'not_found')
  try {
    const stat = await file.stat()
    if (!stat.isFile() || stat.size > maxTranscriptBytes) {
      throw new RpcError('Cursor CLI transcript exceeds the supported read size', 'transcript_too_large')
    }
    const buffer = Buffer.alloc(stat.size)
    let n = 0
    while (n < buffer.length) {
      const { bytesRead } = await file.read(buffer, n, buffer.length - n, n)
      if (bytesRead === 0) break
      n += bytesRead
    }
    const bytes = buffer.subarray(0, buffer.subarray(0, n).lastIndexOf(10) + 1)
    const samePrefix = previous && bytes.length >= previous.length &&
      hash(bytes.subarray(0, previous.length)) === previous.digest
    const content = samePrefix ? bytes.subarray(previous.length) : bytes
    const items = samePrefix ? [...previous.items] : []
    let toSeq = samePrefix ? previous.toSeq : 0
    const lines = content.toString('utf8').split('\n')
    lines.pop() // A newline commits a record. Do not show a partial write.
    for (const line of lines) {
      const record = parseLine(line)
      toSeq++
      if (record?.role !== 'user' && record?.role !== 'assistant') continue
      for (const [i, part] of textParts(record).entries()) {
        const item = { id: `${toSeq}#${i}`, seq: toSeq, role: record.role, kind: 'text', text: part.text }
        const ts = record.timestamp ?? record.ts
        if (typeof ts === 'string' && Number.isFinite(Date.parse(ts))) item.ts = new Date(ts).toISOString()
        items.push(item)
      }
    }
    const digest = hash(bytes)
    const first = bytes.subarray(0, bytes.indexOf(10) + 1)
    // Inode plus the first record identifies a generation after a restart.
    // Within this process the prefix comparison also catches in-place rewrites.
    const identity = hash(Buffer.from(`${entry.id}:${stat.dev}:${stat.ino}:${hash(first)}`))
    const history = samePrefix ? previous.history
      : `cursor-${identity.slice(0, 24)}${previous ? `-${digest.slice(0, 12)}` : ''}`
    return { rev: revision(stat), history, toSeq, items, length: bytes.length, digest }
  } finally {
    await file.close()
  }
}

export function cursorStore(root) {
  let catalog = new Map()
  let pending
  const cache = new Map()

  async function scan() {
    const cli = new Map()
    const chats = join(root, 'chats')
    for (const workspace of await directories(chats)) {
      const folder = join(chats, workspace)
      for (const id of await directories(folder)) {
        if (!uuid.test(id)) continue
        const dir = join(folder, id)
        if (!await regularFile(join(dir, 'store.db'))) continue
        const meta = await metadata(join(dir, 'meta.json'))
        if (meta?.hasConversation !== true || typeof meta.cwd !== 'string' || !isAbsolute(meta.cwd)) continue
        cli.set(id, meta)
      }
    }

    const next = new Map()
    const projects = join(root, 'projects')
    const consider = async (id, path) => {
      const meta = cli.get(id)
      if (!meta) return
      const stats = await regularFile(path)
      if (!stats || stats.size > maxTranscriptBytes) return
      const key = idPrefix + id
      if (next.get(key)?.modified >= stats.mtimeMs) return
      const previous = catalog.get(key)
      const title = previous?.path === path && previous.fileRev === revision(stats)
        ? previous.title : await transcriptTitle(path)
      if (title === null) return
      const row = {
        session_id: key, agent: 'cursor', cwd: meta.cwd, title, status: 'unknown',
        updated_at: new Date(stats.mtimeMs).toISOString(),
        rev: Math.round(Math.max(stats.mtimeMs, stats.ctimeMs) * 1000),
      }
      if (Number.isFinite(meta.createdAtMs) && Number.isFinite(new Date(meta.createdAtMs).getTime())) {
        row.started_at = new Date(meta.createdAtMs).toISOString()
      }
      next.set(key, { id, path, title, modified: stats.mtimeMs, fileRev: revision(stats), row })
    }
    for (const project of await directories(projects)) {
      const folder = join(projects, project, 'agent-transcripts')
      for (const entry of await entries(folder)) {
        if (entry.isDirectory() && cli.has(entry.name)) {
          await consider(entry.name, join(folder, entry.name, entry.name + '.jsonl'))
        } else if (entry.isFile() && entry.name.endsWith('.jsonl')) {
          await consider(entry.name.slice(0, -6), join(folder, entry.name))
        }
      }
    }
    const changed = next.size !== catalog.size ||
      [...next].some(([key, v]) => v.path !== catalog.get(key)?.path || v.fileRev !== catalog.get(key)?.fileRev)
    catalog = next
    return changed
  }

  function refresh() {
    if (!pending) pending = scan().finally(() => { pending = undefined })
    return pending
  }

  async function read(id) {
    let entry = catalog.get(id)
    if (!entry) {
      await refresh()
      entry = catalog.get(id)
    }
    if (!entry) throw new RpcError('Cursor CLI session not found', 'not_found')
    const stats = await regularFile(entry.path)
    if (!stats) {
      cache.delete(id)
      throw new RpcError('Cursor CLI transcript not found', 'not_found')
    }
    if (stats.size > maxTranscriptBytes) {
      throw new RpcError('Cursor CLI transcript exceeds the supported read size', 'transcript_too_large')
    }
    const last = cache.get(id)
    if (last?.rev === revision(stats)) return last
    const value = await snapshot(entry, last)
    cache.delete(id)
    cache.set(id, value)
    while (cache.size > 12) cache.delete(cache.keys().next().value)
    return value
  }

  return {
    refresh,
    rows: () => [...catalog.values()].map(entry => entry.row),
    read,
    async items(params) {
      const result = await read(params.session_id)
      return page(result.items, params, result)
    },
  }
}
