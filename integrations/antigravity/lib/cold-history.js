import { isPagePrompt, page } from "../../runtime-sdk/index.js";

const MAX_HISTORY_BYTES = 48 * 1024 * 1024;
const SOFT_ENTRY_BYTES = 1024 * 1024;
const MAX_ENTRY_BYTES = 8 * 1024 * 1024;
const MAX_TAIL_ITEMS = 2500;
const TARGET_TAIL_TURNS = 10;
const TARGET_TAIL_TURN_ITEMS = 2000;
const MAX_ENTRIES = 256;
// Tips are separately bounded because even transcripts too small or large for a retained tail need tail probes.
const MAX_TIPS = 4096;
const MAX_TIP_BYTES = 16 * 1024;

function objWeight(obj, depth = 0) {
  if (!obj || typeof obj !== "object" || depth > 4) return 64;
  let bytes = 64;
  for (const key of Object.keys(obj)) {
    const value = obj[key];
    if (!Array.isArray(obj)) bytes += key.length * 2;
    bytes += typeof value === "string" ? value.length * 2 : value && typeof value === "object" ? objWeight(value, depth + 1) : 8;
  }
  return bytes;
}

function estimateItemBytes(item) {
  let bytes = 256 + (typeof item.text === "string" ? item.text.length * 2 : 0);
  if (item.tool_input && typeof item.tool_input === "object") bytes += objWeight(item.tool_input);
  if (typeof item.task?.detail === "string") bytes += item.task.detail.length * 2 + 128;
  if (item.image && typeof item.image === "object") bytes += objWeight(item.image);
  return bytes;
}

function cloneValue(value) {
  if (!value || typeof value !== "object") return value;
  if (Array.isArray(value)) return value.map(item => item === undefined ? null : cloneValue(item));
  const out = {};
  for (const [key, item] of Object.entries(value)) {
    if (item !== undefined) Object.defineProperty(out, key, { value: cloneValue(item), enumerable: true, writable: true, configurable: true });
  }
  return out;
}

function isUserTurnBoundary(items, index) {
  const item = items[index];
  if (item?.role !== "user" || (item.kind !== "text" && item.kind !== "image")) return false;
  const previous = items[index - 1];
  return !(previous?.role === "user" && (previous.kind === "text" || previous.kind === "image") && previous.seq === item.seq);
}

function countPagePrompts(items) {
  let turns = 0;
  for (let index = items.length - 1; index >= 0; index--) {
    if (isUserTurnBoundary(items, index) && isPagePrompt(items[index])) turns++;
  }
  return turns;
}

export function createColdHistoryCache() {
  const entries = new Map();
  const tips = new Map();
  let bytes = 0;

  function remove(key) {
    const entry = entries.get(key);
    if (!entry) return;
    bytes -= entry.bytes;
    entries.delete(key);
  }

  function save(key, entry) {
    remove(key);
    while (entries.size >= MAX_ENTRIES || bytes + entry.bytes > MAX_HISTORY_BYTES) {
      remove(entries.keys().next().value);
    }
    entries.set(key, entry);
    bytes += entry.bytes;
  }

  return {
    get(key) {
      const entry = entries.get(key);
      if (entry) {
        entries.delete(key);
        entries.set(key, entry);
      }
      return entry;
    },
    tip(key) {
      const entry = tips.get(key);
      if (entry) { tips.delete(key); tips.set(key, entry); }
      return entry;
    },
    saveTip(key, entry, mapped) {
      let lastSeq = 0, minSeq = Infinity;
      for (const item of mapped.items) {
        if (!item) continue;
        if (item.seq > lastSeq) lastSeq = item.seq;
        if (item.seq < minSeq) minSeq = item.seq;
      }
      const tip = { ...entry, history: mapped.history, toSeq: mapped.toSeq, lastSeq, minSeq: Number.isFinite(minSeq) ? minSeq : 1 };
      tips.delete(key);
      let size = 0;
      try {
        // The revision is shared with the transcript's existing revision bookkeeping.
        size = JSON.stringify(tip, (name, value) => name === "revision" ? undefined : value).length;
      } catch { return; }
      if (size > MAX_TIP_BYTES) return;
      while (tips.size >= MAX_TIPS) tips.delete(tips.keys().next().value);
      tips.set(key, tip);
    },
    get tips() { return tips.size; },
    saveTail(key, entry, mapped) {
      const { items, history, toSeq } = mapped;
      const tail = [];
      let first = items.length;
      let bytes = 512 + history.length * 2;
      let tailPrompts = 0;
      // Keep complete step groups so page() can still honor sequence boundaries.
      while (first > 0 && tail.length < MAX_TAIL_ITEMS) {
        const seq = items[first - 1].seq;
        let start = first;
        let groupBytes = 0;
        const group = [];
        while (start > 0 && items[start - 1].seq === seq) {
          const candidate = items[--start];
          groupBytes += estimateItemBytes(candidate);
          if (bytes + groupBytes > MAX_ENTRY_BYTES) break;
          group.push(candidate);
        }
        if (bytes + groupBytes > MAX_ENTRY_BYTES) break;
        if (tail.length && bytes + groupBytes > SOFT_ENTRY_BYTES &&
            (tailPrompts >= TARGET_TAIL_TURNS || tail.length >= TARGET_TAIL_TURN_ITEMS)) break;
        for (let index = start; index < first; index++) {
          if (isUserTurnBoundary(items, index) && isPagePrompt(items[index])) tailPrompts++;
        }
        for (const candidate of group) tail.push(cloneValue(candidate));
        first = start;
        bytes += groupBytes;
      }
      if (tail.length || !first) {
        let minSeq = Infinity;
        let prefixMaxSeq = 0;
        let prefixPagePrompts = 0;
        let lastPrefixPrompt = -1;
        for (let i = 0; i < first; i++) {
          const s = items[i].seq;
          if (s < minSeq) minSeq = s;
          if (s > prefixMaxSeq) prefixMaxSeq = s;
          if (isUserTurnBoundary(items, i) && isPagePrompt(items[i])) {
            prefixPagePrompts++;
            lastPrefixPrompt = i;
          }
        }
        tail.reverse();
        for (let i = 0; i < tail.length; i++) {
          if (tail[i].seq < minSeq) minSeq = tail[i].seq;
        }
        save(key, {
          ...entry,
          bytes,
          tail,
          complete: first === 0,
          history,
          toSeq,
          minSeq: Number.isFinite(minSeq) ? minSeq : 0,
          prefixMaxSeq,
          prefixPagePrompts,
          prefixPromptDistance: lastPrefixPrompt >= 0 ? first - lastPrefixPrompt : 0,
        });
      }
    },
    saveItem(key, entry, item) {
      const bytes = estimateItemBytes(item);
      if (bytes <= MAX_ENTRY_BYTES) save(key, { ...entry, bytes, item: cloneValue(item) });
    },
    clear() {
      entries.clear();
      tips.clear();
      bytes = 0;
    },
  };
}

export function coldTailPage(entry, params) {
  if (!entry || !Array.isArray(entry.tail)) return;
  if (params.through_seq > 0) {
    const from = typeof params.from_seq === "number" ? params.from_seq : 1;
    if (entry.complete || from > entry.prefixMaxSeq) return page(entry.tail, params, entry);
    return;
  }
  if (params.after_seq != null) {
    if (params.after_seq >= entry.toSeq) return page([], params, entry);
    if (entry.complete || params.after_seq >= entry.prefixMaxSeq) return page(entry.tail, params, entry);
    return;
  }
  if (entry.complete) return page(entry.tail, params, entry);
  const beforeSeq = params.before_seq > 0 ? params.before_seq : 0;
  if (beforeSeq === 1 && entry.minSeq >= 1) {
    return { items: [], has_more: false, history: entry.history, to_seq: 0 };
  }
  if (typeof entry.prefixMaxSeq !== "number" || (beforeSeq && beforeSeq <= entry.prefixMaxSeq)) return;
  const tailBefore = beforeSeq ? entry.tail.filter(item => item.seq < beforeSeq) : entry.tail;
  if (!tailBefore.length || tailBefore[0].seq <= entry.prefixMaxSeq) return;
  const result = page(entry.tail, params, entry);
  if (!(params.turns > 0)) {
    const limit = params.limit > 0 ? Math.min(params.limit, 500) : 80;
    if (result.has_more) return result;
    return tailBefore.length >= limit ? { ...result, has_more: true } : undefined;
  }
  const want = Math.min(Math.max(1, Math.floor(params.turns)), 10);
  const maxItems = params.limit > 0 ? Math.min(Math.max(1, Math.floor(params.limit)), 2000) : 2000;
  if (countPagePrompts(result.items) >= want || tailBefore.length >= maxItems) {
    return result.has_more ? result : { ...result, has_more: true };
  }
  const noReachablePrefixPrompt = entry.prefixPagePrompts === 0 ||
    (entry.prefixPromptDistance > 0 && entry.prefixPromptDistance + tailBefore.length > maxItems);
  if (noReachablePrefixPrompt && !countPagePrompts(tailBefore) &&
      tailBefore.some(item => item.role === "user" && (item.kind === "text" || item.kind === "image"))) {
    return result.has_more ? result : { ...result, has_more: true };
  }
}

// Answer only probes that need no retained item from an unchanged transcript.
export function coldTipPage(entry, params) {
  if (!entry || typeof params.through_seq === "number" && params.through_seq > 0) return;
  if (params.after_seq != null) return params.after_seq >= entry.toSeq && params.after_seq >= entry.lastSeq ? page([], params, entry) : undefined;
  if (params.before_seq === 1 && entry.minSeq >= 1) return page([], params, entry);
}
