// Typing into a terminal the page reads by screen (#19343: an Orca terminal, or a node or herdr too old to stream). Its
// keys go through `POST …/keys` as text and key names, the way Android and iOS send them, not as bytes into a stream
// (docs/integrations/terminal.md "32. Orca terminals at the phone's size"). xterm's bytes are turned back into the
// names `encodeKey` (lib/terminal.ts) makes bytes of; the node turns them into its engine's bytes and applies the same
// typing gate as for every other client. What is typed while a request is on its way rides in the next one (Android's
// KeyBatcher): text first, then keys, and a backspace takes back text not sent yet.

/** One thing typed: text as it is, or a key by name ("enter", "ctrl+c", "alt+left"). */
export type KeyInput = { text: string } | { key: string };

/** The body of `POST …/keys`: the text is typed first, then the keys are pressed in order. */
export interface KeysRequest {
  keys: string[];
  text: string;
}

const CURSOR: Record<string, string> = { A: "up", B: "down", C: "right", D: "left", H: "home", F: "end", P: "f1", Q: "f2", R: "f3", S: "f4" };
const TILDE: Record<string, string> = {
  1: "home", 2: "insert", 3: "delete", 4: "end", 5: "pageup", 6: "pagedown", 7: "home", 8: "end",
  15: "f5", 17: "f6", 18: "f7", 19: "f8", 20: "f9", 21: "f10", 23: "f11", 24: "f12",
};
const CTRL_PUNCT: Record<number, string> = { 0x1c: "\\", 0x1d: "]", 0x1e: "^", 0x1f: "_" };

/** xterm's modifier parameter (1 + shift 1 + alt 2 + ctrl 4) as name prefixes; null for one with meta or out of range. */
function modifierNames(param: string | undefined): string[] | null {
  if (param === undefined || param === "") return [];
  const bits = Number(param) - 1;
  if (!Number.isInteger(bits) || bits < 0 || bits > 7) return null;
  const out: string[] = [];
  if (bits & 4) out.push("ctrl");
  if (bits & 2) out.push("alt");
  if (bits & 1) out.push("shift");
  return out;
}

const named = (mods: string[], base: string) => [...mods, base].join("+");

/** A CSI or SS3 sequence (ESC and what follows it) by name; null for one no key name stands for. */
function sequenceName(seq: string): string | null {
  if (seq === "\x1b[Z") return "shift+tab";
  let m = /^\x1bO([A-DHFP-S])$/.exec(seq);
  if (m) return CURSOR[m[1]];
  m = /^\x1b\[(?:1;(\d+))?([A-DHFP-S])$/.exec(seq);
  if (m) {
    const mods = modifierNames(m[1]);
    return mods ? named(mods, CURSOR[m[2]]) : null;
  }
  m = /^\x1b\[(\d+)(?:;(\d+))?~$/.exec(seq);
  if (m && TILDE[m[1]]) {
    const mods = modifierNames(m[2]);
    return mods ? named(mods, TILDE[m[1]]) : null;
  }
  return null;
}

/** A control character (below space, or DEL) by name; null for a printable one. */
function controlName(code: number): string | null {
  switch (code) {
    case 0x0d:
      return "enter";
    case 0x0a:
      return "ctrl+j";
    case 0x09:
      return "tab";
    case 0x7f:
      return "backspace";
    case 0x1b:
      return "esc";
    case 0x00:
      return "ctrl+space";
  }
  if (code >= 0x01 && code <= 0x1a) return `ctrl+${String.fromCharCode(code + 0x60)}`;
  if (CTRL_PUNCT[code]) return `ctrl+${CTRL_PUNCT[code]}`;
  return null;
}

/** What alt (xterm sends ESC before the key) makes of the character after it. */
function altName(ch: string): string {
  const code = ch.codePointAt(0)!;
  const control = controlName(code);
  if (control) return control.startsWith("ctrl+") ? `ctrl+alt+${control.slice(5)}` : `alt+${control}`;
  if (ch === " ") return "alt+space";
  if (ch !== ch.toLowerCase() && ch.toUpperCase() === ch) return `alt+shift+${ch.toLowerCase()}`;
  return `alt+${ch}`;
}

/**
 * What xterm sends (`onData`, a key bar key's bytes) as text and key names, in order: printable characters are text,
 * a control character or escape sequence is a key. A sequence no key name stands for (a focus or mouse report) is
 * left out: the node could only refuse it.
 */
export function keyInputsForBytes(data: string): KeyInput[] {
  const out: KeyInput[] = [];
  let text = "";
  const key = (name: string) => {
    if (text) out.push({ text });
    text = "";
    out.push({ key: name });
  };
  const chars = Array.from(data);
  for (let i = 0; i < chars.length; i++) {
    const ch = chars[i];
    const code = ch.codePointAt(0)!;
    if (code !== 0x1b) {
      const name = controlName(code);
      if (name) key(name);
      else text += ch;
      continue;
    }
    const rest = chars.slice(i).join("");
    // CSI: parameter bytes, intermediate bytes, a final byte; SS3: one final byte
    const seq = /^\x1b(?:\[[\x30-\x3f]*[\x20-\x2f]*[\x40-\x7e]|O[\x40-\x7e])/.exec(rest)?.[0];
    if (seq) {
      const name = sequenceName(seq);
      if (name) key(name);
      i += seq.length - 1;
      continue;
    }
    // ESC with one character after it is alt with that character (ESC [ or ESC O at the end too)
    const next = chars[i + 1];
    if (next === undefined) key("esc");
    else {
      key(next === "\x1b" ? "alt+esc" : altName(next));
      i++;
    }
  }
  if (text) out.push({ text });
  return out;
}

/** The last grapheme of `text` (an emoji with its modifiers, a letter with its accents), as a backspace takes it. */
function lastGrapheme(text: string): string {
  const Segmenter = (Intl as { Segmenter?: typeof Intl.Segmenter }).Segmenter;
  if (Segmenter) {
    let last = "";
    for (const s of new Segmenter(undefined, { granularity: "grapheme" }).segment(text)) last = s.segment;
    return last;
  }
  return Array.from(text).pop() ?? "";
}

/**
 * Keys typed while a request is on its way, in the `/keys` order (Android's `KeyBatcher`): runs of text join, a
 * backspace takes back the last character of text not sent yet, and `take` hands out the next request — the text at
 * the front and the keys after it, up to the next text.
 */
export class KeyBatcher {
  private pending: KeyInput[] = [];

  get size(): number {
    return this.pending.length;
  }

  push(input: KeyInput) {
    const last = this.pending[this.pending.length - 1];
    if ("text" in input) {
      if (!input.text) return;
      if (last && "text" in last) this.pending[this.pending.length - 1] = { text: last.text + input.text };
      else this.pending.push(input);
      return;
    }
    if (input.key === "backspace" && last && "text" in last) {
      const text = last.text.slice(0, last.text.length - lastGrapheme(last.text).length);
      if (text) this.pending[this.pending.length - 1] = { text };
      else this.pending.pop();
      return;
    }
    this.pending.push(input);
  }

  take(): KeysRequest | null {
    if (!this.pending.length) return null;
    let i = 0;
    let text = "";
    const first = this.pending[0];
    if ("text" in first) {
      text = first.text;
      i = 1;
    }
    const keys: string[] = [];
    for (; i < this.pending.length; i++) {
      const p = this.pending[i];
      if (!("key" in p)) break;
      keys.push(p.key);
    }
    this.pending.splice(0, i);
    return { keys, text };
  }

  clear() {
    this.pending = [];
  }
}
