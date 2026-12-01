import { realpathSync } from 'node:fs'
import { homedir } from 'node:os'
import { join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { createRuntime, light, RpcError } from '../runtime-sdk/index.js'
import { cursorStore } from './store.mjs'

export function createCursorRuntime({
  root = process.env.PERSONA_CURSOR_HOME ?? join(homedir(), '.cursor'),
  socketPath,
  pollMs = 3000,
  log = message => console.error(message),
} = {}) {
  const store = cursorStore(root)
  const watched = new Map()
  let timer
  let stopped = false

  const rt = createRuntime({
    listSessions: () => rt.recent(store.rows(), { pinned: row => watched.has(row.session_id) }),
    items: params => store.items(params),
    async item({ session_id, id, item_id }) {
      const { items } = await store.read(session_id)
      const item = items.find(entry => entry.id === (item_id ?? id))
      if (!item) throw new RpcError('Cursor CLI message not found', 'not_found')
      return item
    },
    async cursor(id) {
      const { toSeq, history } = await store.read(id)
      return { to_seq: toSeq, history }
    },
    watchChanged(id, watching) {
      if (watching) {
        // Start reading now, before the next inventory poll can expose a later revision.
        const initial = store.read(id).catch(() => null)
        watched.set(id, { initial, snapshot: null })
      } else {
        watched.delete(id)
      }
    },
  }, { runtime: 'cursor-cli', name: 'Cursor CLI', agent: 'cursor', socketPath, log })

  async function poll() {
    try {
      if (await store.refresh()) rt.sessionsChanged()
      for (const [id, watch] of watched) {
        try {
          const before = watch.snapshot ?? await watch.initial
          const now = await store.read(id)
          if (watched.get(id) !== watch || stopped) continue
          watch.snapshot = now
          if (!before || before.rev === now.rev) continue
          if (before.history === now.history) {
            rt.append(id, {
              items: now.items.filter(item => item.seq > before.toSeq).map(light),
              fromSeq: before.toSeq, toSeq: now.toSeq, history: now.history,
            })
          } else {
            // A changed history with no covered range tells the client to fetch the replacement.
            rt.append(id, { toSeq: now.toSeq, history: now.history })
          }
        } catch (err) {
          if (err.code === 'not_found' || err.code === 'ENOENT') watched.delete(id)
          else log(`Cursor CLI snapshot: ${err.code ?? err.name}`)
        }
      }
    } catch (err) {
      log(`Cursor CLI inventory: ${err.code ?? err.name}`)
    } finally {
      if (!stopped) timer = setTimeout(poll, pollMs)
    }
  }

  return {
    async start() {
      await store.refresh()
      if (stopped) return
      rt.start()
      timer = setTimeout(poll, pollMs)
    },
    stop() {
      stopped = true
      clearTimeout(timer)
      rt.stop()
    },
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(realpathSync(process.argv[1])).href) {
  const runtime = createCursorRuntime()
  for (const signal of ['SIGINT', 'SIGTERM']) process.once(signal, () => runtime.stop())
  await runtime.start()
}
