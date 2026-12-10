export type MdBlock =
  | { t: "h"; level: number; text: string }
  | { t: "p"; text: string }
  | { t: "ul"; items: string[] }
  | { t: "code"; text: string };
export type Inline = { k: "text" | "b" | "i" | "code"; s: string };

/** Tiny structured markdown subset -> data (rendered via React text nodes, never HTML). */
export function parseMarkdown(src: string): MdBlock[] {
  const out: MdBlock[] = [];
  const lines = src.replace(/\r/g, "").split("\n");
  let para: string[] = [], list: string[] = [];
  const flush = () => {
    if (para.length) out.push({ t: "p", text: para.join(" ") });
    if (list.length) out.push({ t: "ul", items: list });
    para = []; list = [];
  };
  for (let i = 0; i < lines.length; i++) {
    const l = lines[i];
    if (l.startsWith("```")) {
      flush();
      const buf: string[] = [];
      for (i++; i < lines.length && !lines[i].startsWith("```"); i++) buf.push(lines[i]);
      out.push({ t: "code", text: buf.join("\n") });
      continue;
    }
    const h = /^(#{1,4})\s+(.*)$/.exec(l);
    const li = /^\s*[-*]\s+(.*)$/.exec(l);
    if (h) { flush(); out.push({ t: "h", level: h[1].length, text: h[2] }); }
    else if (li) { if (para.length) flush(); list.push(li[1]); }
    else if (!l.trim()) flush();
    else { if (list.length) flush(); para.push(l.trim()); }
  }
  flush();
  return out;
}

export function parseInline(s: string): Inline[] {
  const out: Inline[] = [];
  const re = /(\*\*[^*]+\*\*|`[^`]+`|\*[^*]+\*)/g;
  let last = 0, m: RegExpExecArray | null;
  while ((m = re.exec(s))) {
    if (m.index > last) out.push({ k: "text", s: s.slice(last, m.index) });
    const t = m[0];
    out.push(t.startsWith("**") ? { k: "b", s: t.slice(2, -2) } : t.startsWith("`") ? { k: "code", s: t.slice(1, -1) } : { k: "i", s: t.slice(1, -1) });
    last = m.index + t.length;
  }
  if (last < s.length) out.push({ k: "text", s: s.slice(last) });
  return out;
}

export type DiffKind = "add" | "del" | "hunk" | "ctx";
export function parseDiff(text: string): { kind: DiffKind; text: string }[] {
  return text.replace(/\r/g, "").split("\n").map((l) => ({
    kind: l.startsWith("@@") ? "hunk" : l.startsWith("+") && !l.startsWith("+++") ? "add" : l.startsWith("-") && !l.startsWith("---") ? "del" : "ctx",
    text: l,
  }));
}
