import { page } from "../../runtime-sdk/index.js";

const MAX_HISTORY_BYTES = 24 * 1024 * 1024;
const MAX_ENTRY_BYTES = 1024 * 1024;
const MAX_ENTRIES = 256;

function retainedSize(json) {
  // Include room for parsed objects as well as the serialized payload.
  return 256 + json.length * 3;
}

export function createColdHistoryCache() {
  const entries = new Map();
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
    saveTail(key, entry, mapped) {
      const { items, history, toSeq } = mapped;
      const tail = [];
      let first = items.length;
      let bytes = 512 + history.length * 2;
      // Keep complete step groups so page() can still honor sequence boundaries.
      while (first > 0 && tail.length <= 500) {
        const seq = items[first - 1].seq;
        let start = first;
        let groupBytes = 0;
        const group = [];
        while (start > 0 && items[start - 1].seq === seq) {
          const json = JSON.stringify(items[--start]);
          groupBytes += retainedSize(json);
          if (bytes + groupBytes > MAX_ENTRY_BYTES) break;
          group.push(json);
        }
        if (bytes + groupBytes > MAX_ENTRY_BYTES) break;
        for (const json of group) tail.push(JSON.parse(json));
        first = start;
        bytes += groupBytes;
      }
      if (tail.length || !first) save(key, { ...entry, bytes, tail: tail.reverse(), complete: first === 0, history, toSeq });
    },
    saveItem(key, entry, item) {
      const json = JSON.stringify(item);
      const bytes = retainedSize(json);
      if (bytes <= MAX_ENTRY_BYTES) save(key, { ...entry, bytes, item: JSON.parse(json) });
    },
    clear() {
      entries.clear();
      bytes = 0;
    },
  };
}

export function coldTailPage(entry, params) {
  if (!entry || params.after_seq != null || params.through_seq > 0 || params.before_seq > 0) return;
  const result = page(entry.tail, params, entry);
  // A partial tail can answer only when page() finds its start inside the retained suffix.
  if (entry.complete || !(params.turns > 0) && result.has_more) return result;
}
