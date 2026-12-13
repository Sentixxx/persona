import { credentialOwner, onCredentialChange } from "./api";
import { feedCacheScope, fingerprint, scopedKey } from "./feed-cache";

export interface TranslationState {
  key: string;
  owner: string;
  text?: string;
  shown?: boolean;
  pending?: boolean;
  error?: string;
  notice?: string;
}

export const KEPT = 200;
export const KEPT_DAYS = 30;
const DAY = 86_400_000;
const drawn = new Map<string, TranslationState>();
const pending = new Map<string, Promise<string | undefined>>();
onCredentialChange(() => {
  drawn.clear();
  pending.clear();
});

export function visible(key: string, owner: string) {
  const entry = drawn.get(key);
  return entry?.owner === owner ? entry : undefined;
}

export function translationStore() {
  return scopedKey(feedCacheScope(), "replyTranslations");
}

type Preferences = Record<string, number>;
let cached: string | null | undefined;
let preferences: Preferences = {};

function read(store: string): Preferences {
  const raw = localStorage.getItem(store);
  if (raw !== cached) {
    cached = raw;
    preferences = {};
    const parsed = JSON.parse(raw ?? "null");
    if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) preferences = parsed;
  }
  return preferences;
}

function valid(at: number, now: number) {
  return Number.isFinite(at) && at <= now && now - at < KEPT_DAYS * DAY;
}

export function keptTranslation(key: string) {
  try {
    const store = translationStore();
    if (!store) return false;
    const saved = read(store);
    return !!cached && valid(saved[fingerprint(key)], Date.now());
  } catch {
    return false;
  }
}

export function keepTranslation(entry: TranslationState) {
  const { key, shown } = entry;
  drawn.delete(key);
  if (shown) {
    drawn.set(key, entry);
    if (drawn.size > KEPT) drawn.delete(drawn.keys().next().value!);
  }
  try {
    const store = translationStore();
    if (!store) return;
    const id = fingerprint(key);
    const now = Date.now();
    const saved = read(store);
    if (shown && valid(saved[id], now) && now - saved[id] < DAY) return;
    const next = { ...saved };
    delete next[id];
    const entries = Object.entries(next).filter(([, at]) => valid(at, now)).sort((left, right) => right[1] - left[1]);
    if (shown) entries.unshift([id, now]);
    if (entries.length) localStorage.setItem(store, JSON.stringify(Object.fromEntries(entries.slice(0, KEPT))));
    else localStorage.removeItem(store);
  } catch {
    return;
  }
}

export async function select({ key, owner, manager, target, source, remember, restore, value, active, update }: {
  key: string; owner: string; manager: string; target: string;
  source: string | (() => Promise<string>);
  remember: boolean; restore: boolean; value?: TranslationState;
  active: () => boolean; update: (state: Partial<TranslationState>) => void;
}) {
  if (restore && !pending.has(key) && !keptTranslation(key)) return;
  let text = value?.text;
  if (!text) {
    update({ pending: true });
    let request = remember && pending.get(key);
    if (!request) {
      const { translateSelection } = await import("./translate");
      if (!active()) return;
      const whole = typeof source === "string" ? source : await source();
      if (!active()) return;
      request = translateSelection(whole, target, manager, active, (notice) => update({ pending: true, notice }));
      if (remember) pending.set(key, request);
    }
    try {
      text = await request;
    } finally {
      if (pending.get(key) === request) pending.delete(key);
    }
  }
  if (!text) return update({});
  if (credentialOwner() !== owner) return;
  const entry = { key, owner, text, shown: !value?.shown };
  if (remember) keepTranslation(entry);
  update(entry);
}
