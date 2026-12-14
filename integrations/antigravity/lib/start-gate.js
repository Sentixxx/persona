import { readFileSync as fsReadFileSync } from 'node:fs'
import { freemem as osFreemem, totalmem as osTotalmem } from 'node:os'
import { performance } from 'node:perf_hooks'
import { setTimeout as delay } from 'node:timers/promises'

export const SHARED_ACP_MIN = 1
export const SHARED_ACP_MAX = 64
export const SHARED_ACP_FALLBACK = 4
export const SHARED_ACP_BYTES_PER_WORKER = 2 * 1024 * 1024 * 1024
export const DEFAULT_COLD_START_GATE_MS = 3_000
export const MAX_COLD_START_GATE_MS = 15_000
export const DEFAULT_SHARED_ADMISSION_WAIT_MS = 5_000
export const MAX_SHARED_ADMISSION_WAIT_MS = 30_000

export function boundedOption(value, fallback, max) {
  if (value === undefined || value === '') return fallback
  const n = Number(value)
  return Number.isFinite(n) && n >= 0 ? Math.min(Math.floor(n), max) : fallback
}

function readIntFile(path, readFileSync) {
  try {
    const text = String(readFileSync(path, 'utf8')).trim()
    if (!text || text === 'max') return NaN
    const value = Number(text)
    return Number.isFinite(value) && value >= 0 ? value : NaN
  } catch {
    return NaN
  }
}

function parseLinuxMeminfoBytes(text) {
  const field = (name) => {
    const match = new RegExp(`^${name}:\\s+(\\d+)\\s+kB\\b`, 'm').exec(text)
    return match ? Number(match[1]) * 1024 : NaN
  }
  const available = field('MemAvailable')
  if (Number.isFinite(available) && available > 0) return available
  const parts = [field('MemFree'), field('Buffers'), field('Cached')].filter((v) => Number.isFinite(v) && v >= 0)
  return parts.length ? parts.reduce((sum, v) => sum + v, 0) : NaN
}

export function readAvailableMemoryBytes({
  platform = process.platform,
  readFileSync = fsReadFileSync,
  totalmem = osTotalmem,
  freemem = osFreemem,
} = {}) {
  const safeTotal = () => {
    try {
      const n = Number(totalmem())
      return Number.isFinite(n) && n > 0 ? n : NaN
    } catch {
      return NaN
    }
  }
  const safeFree = () => {
    try {
      const n = Number(freemem())
      return Number.isFinite(n) && n > 0 ? n : NaN
    } catch {
      return NaN
    }
  }
  if (platform === 'linux') {
    let available = NaN
    try {
      available = parseLinuxMeminfoBytes(String(readFileSync('/proc/meminfo', 'utf8')))
    } catch {}
    const total = safeTotal()
    if (!Number.isFinite(available) || available <= 0) available = total
    const cgroupV2Max = readIntFile('/sys/fs/cgroup/memory.max', readFileSync)
    if (Number.isFinite(cgroupV2Max) && cgroupV2Max > 0) {
      const current = readIntFile('/sys/fs/cgroup/memory.current', readFileSync)
      const remaining = Number.isFinite(current) ? Math.max(0, cgroupV2Max - current) : cgroupV2Max
      available = Number.isFinite(available) ? Math.min(available, remaining) : remaining
    } else {
      const cgroupV1Max = readIntFile('/sys/fs/cgroup/memory/memory.limit_in_bytes', readFileSync)
      const cap = Number.isFinite(total) && total > 0 ? total * 2 : 1e15
      if (Number.isFinite(cgroupV1Max) && cgroupV1Max > 0 && cgroupV1Max < cap) {
        const usage = readIntFile('/sys/fs/cgroup/memory/memory.usage_in_bytes', readFileSync)
        const remaining = Number.isFinite(usage) ? Math.max(0, cgroupV1Max - usage) : cgroupV1Max
        available = Number.isFinite(available) ? Math.min(available, remaining) : remaining
      }
    }
    return Number.isFinite(available) && available > 0 ? available : NaN
  }
  if (platform === 'win32') {
    const free = safeFree()
    return Number.isFinite(free) ? free : safeTotal()
  }
  return safeTotal()
}

export function estimateSharedAcpMax(availableBytes) {
  if (!Number.isFinite(availableBytes) || availableBytes <= 0) return SHARED_ACP_FALLBACK
  return Math.max(SHARED_ACP_MIN, Math.min(SHARED_ACP_MAX, Math.floor(availableBytes / SHARED_ACP_BYTES_PER_WORKER)))
}

export function resolveSharedAcpMax({ option, env, availableBytes, readAvailable = readAvailableMemoryBytes } = {}) {
  const hasOption = option !== undefined && option !== ''
  const raw = hasOption ? option : env
  if (raw !== undefined && raw !== '') {
    const n = Number(raw)
    if (Number.isFinite(n) && n >= 0) {
      return {
        limit: Math.max(SHARED_ACP_MIN, Math.min(SHARED_ACP_MAX, Math.floor(n))),
        source: hasOption ? 'option' : 'env',
        availableBytes: NaN,
      }
    }
  }
  const bytes = availableBytes !== undefined ? availableBytes : readAvailable()
  const known = Number.isFinite(bytes) && bytes > 0
  return {
    limit: estimateSharedAcpMax(bytes),
    source: known ? 'memory' : 'fallback',
    availableBytes: known ? bytes : NaN,
  }
}

function busySourceOf(value) {
  return typeof value === "string" ? value : "";
}
function abortErrorOf(signal) {
  if (signal.reason !== undefined) return signal.reason;
  const err = new Error("The operation was aborted");
  err.name = "AbortError";
  return err;
}
export async function waitForColdStart({ busy, signal, log = ()=>{}, maxMs = DEFAULT_COLD_START_GATE_MS, pollMs = 250 }) {
  if (!(maxMs > 0)) {
    signal?.throwIfAborted?.();
    return "skipped";
  }
  const deadline = performance.now() + maxMs;
  let waiting = false;
  let lastSource = "";
  let curBusy = false;
  while(!signal?.aborted && performance.now() < deadline && (curBusy = busy())){
    lastSource = busySourceOf(curBusy) || lastSource;
    if (!waiting) {
      waiting = true;
      log(JSON.stringify({
        event: "agy_cold_start_gate",
        outcome: "waiting",
        maxMs,
        ...lastSource ? {
          source: lastSource
        } : {}
      }));
    }
    await delay(Math.min(pollMs, Math.max(0, deadline - performance.now())), undefined, signal ? { signal } : undefined);
  }
  signal?.throwIfAborted?.();
  if (!waiting) return "idle";
  const finalBusy = performance.now() >= deadline ? busy() : false;
  const outcome = finalBusy ? "timeout" : "idle";
  const outSource = outcome === "timeout" ? busySourceOf(finalBusy) || lastSource : "";
  log(JSON.stringify({
    event: "agy_cold_start_gate",
    outcome,
    ...outSource ? {
      source: outSource
    } : {}
  }));
  return outcome;
}
export function createColdStartGate({ cooldownMs = 60_000, maxCooldownMs, now = ()=>performance.now() } = {}) {
  const capCooldownMs = Math.max(cooldownMs, maxCooldownMs ?? cooldownMs * 4);
  let sustainedUntil = 0;
  let consecutiveTimeouts = 0;
  let generation = 0;
  let inFlight = null;
  return {
    async wait ({ busy, signal, log = ()=>{}, maxMs = DEFAULT_COLD_START_GATE_MS, pollMs = 250 }) {
      signal?.throwIfAborted?.();
      if (!(maxMs > 0)) return "skipped";
      const gateStartedAt = Date.now();
      const firstBusy = busy(gateStartedAt);
      if (!firstBusy) {
        if (!inFlight) {
          sustainedUntil = 0;
          consecutiveTimeouts = 0;
        }
        return "idle";
      }
      const source = busySourceOf(firstBusy);
      const startAt = now();
      if (sustainedUntil > startAt) {
        log(JSON.stringify({
          event: "agy_cold_start_gate",
          outcome: "skipped_sustained",
          maxMs,
          ...source ? {
            source
          } : {}
        }));
        return "skipped_sustained";
      }
      let flight = inFlight;
      if (!flight) {
        const gen = generation;
        const controller = new AbortController();
        const deadline = startAt + maxMs;
        const waiters = new Set();
        const created = {
          deadline,
          controller,
          waiters,
          promise: Promise.resolve("idle")
        };
        flight = created;
        inFlight = created;
        created.promise = (async ()=>{
          let waiting = false;
          let lastSource = source;
          try {
            let curBusy = firstBusy;
            while(!controller.signal.aborted && now() < deadline && curBusy){
              lastSource = busySourceOf(curBusy) || lastSource;
              if (!waiting) {
                waiting = true;
                log(JSON.stringify({
                  event: "agy_cold_start_gate",
                  outcome: "waiting",
                  maxMs,
                  ...lastSource ? {
                    source: lastSource
                  } : {}
                }));
              }
              await delay(Math.min(pollMs, Math.max(0, deadline - now())), undefined, {
                signal: controller.signal
              });
              curBusy = busy(gateStartedAt);
            }
            if (controller.signal.aborted) return "idle";
            const stillBusy = waiting ? curBusy : busy(gateStartedAt);
            if (!stillBusy) {
              if (gen === generation) {
                sustainedUntil = 0;
                consecutiveTimeouts = 0;
              }
              if (waiting) log(JSON.stringify({
                event: "agy_cold_start_gate",
                outcome: "idle"
              }));
              return "idle";
            }
            lastSource = busySourceOf(stillBusy) || lastSource;
            if (gen === generation) {
              const backoffMs = Math.min(capCooldownMs, cooldownMs * 2 ** Math.min(consecutiveTimeouts, 6));
              consecutiveTimeouts++;
              sustainedUntil = now() + backoffMs;
            }
            if (waiting) log(JSON.stringify({
              event: "agy_cold_start_gate",
              outcome: "timeout",
              ...lastSource ? {
                source: lastSource
              } : {}
            }));
            return "timeout";
          } catch (err) {
            if (controller.signal.aborted) return "idle";
            throw err;
          } finally{
            if (inFlight === created) inFlight = null;
          }
        })();
      }
      const token = Symbol();
      flight.waiters.add(token);
      const callerDeadline = startAt + maxMs;
      const ownCapMs = callerDeadline < flight.deadline ? Math.max(0, callerDeadline - now()) : -1;
      let onAbort;
      let capTimer;
      const detach = ()=>{
        clearTimeout(capTimer);
        if (onAbort && signal) signal.removeEventListener("abort", onAbort);
        flight.waiters.delete(token);
        if (flight.waiters.size === 0 && !flight.controller.signal.aborted) {
          if (inFlight === flight) inFlight = null;
          flight.controller.abort();
        }
      };
      try {
        if (signal?.aborted) {
          detach();
          signal.throwIfAborted();
        }
        const races = [
          flight.promise
        ];
        if (signal) races.push(new Promise((_, reject)=>{
          onAbort = ()=>{
            detach();
            reject(abortErrorOf(signal));
          };
          signal.addEventListener("abort", onAbort, {
            once: true
          });
        }));
        if (ownCapMs >= 0) {
          races.push(new Promise((resolve)=>{
            capTimer = setTimeout(()=>resolve("timeout"), ownCapMs);
            capTimer.unref?.();
          }));
        }
        const outcome = await Promise.race(races);
        signal?.throwIfAborted?.();
        return outcome;
      } finally{
        detach();
      }
    },
    reset () {
      generation++;
      sustainedUntil = 0;
      consecutiveTimeouts = 0;
      const prev = inFlight;
      inFlight = null;
      prev?.controller.abort();
    }
  };
}
