import type { Action, ActionInput, BlockView, DisclosureNode, Item, Option, Section, Tone, TrailingAction } from "../types";

/**
 * Accepts both block shapes the Hub can return and yields the renderer's `BlockView`:
 *  - sectioned: `{ title, sections: [{ key, items: Item[] }] }` (already renderer-ready; passed through)
 *  - capbridge: `{ key, title, status, primitives: [{ type, ... }] }` with actions shaped as
 *    `{ type: "post" | "open_sheet" | "open_route", label, path, payload?, inputs? }`
 */
type Rec = Record<string, unknown>;
const isRec = (v: unknown): v is Rec => !!v && typeof v === "object" && !Array.isArray(v);
const str = (v: unknown): string => (typeof v === "string" ? v : v == null ? "" : String(v));
const arr = (v: unknown): unknown[] => (Array.isArray(v) ? v : []);

const STATUS_TONE: Record<string, Tone> = {
  working: "good", ready: "good", completed: "good", approved: "good",
  waiting: "warn", needs_you: "warn", in_review: "warn", at_capacity: "warn", hibernated: "warn", partial: "warn",
  error: "bad", blocked: "bad", no_ready_computers: "bad", unavailable: "bad",
};
const tone = (s: string): Tone | undefined => STATUS_TONE[s];

/** Map a capbridge action (`type`/`path`/`payload`/`inputs`) to the renderer's `Action`. */
export function normalizeAction(raw: unknown): Action | undefined {
  if (!isRec(raw)) return undefined;
  if (typeof raw.kind === "string") return raw as unknown as Action; // already renderer-shaped
  const path = str(raw.path);
  switch (raw.type) {
    case "post": {
      const inputs = arr(raw.inputs).flatMap((i): ActionInput[] => isRec(i) && typeof i.key === "string"
        ? [{ key: i.key, label: str(i.label) || i.key, type: i.type === "picker" ? "picker" : "text", source: typeof i.source === "string" ? i.source : undefined }]
        : []);
      return { kind: "http", method: "POST", url: path, body: raw.payload, inputs: inputs.length ? inputs : undefined };
    }
    case "open_sheet":
      return { kind: "open_sheet", source: path };
    case "open_route": {
      // Hub-owned shell routes (/w/...) stay inside the workspace; built-in session routes (/s/...) escape the active Web Shell cookie.
      if (/^\/w\//.test(path)) return { kind: "open_route", route: path };
      if (/^\/s\//.test(path)) return { kind: "open_web", url: `${path}${path.includes("?") ? "&" : "?"}shell=builtin` };
      return { kind: "open_web", url: path };
    }
    default:
      return undefined;
  }
}

function labelled(raw: unknown): { label: string; action: Action }[] {
  return arr(raw).flatMap((a) => {
    const action = normalizeAction(a);
    return action && isRec(a) ? [{ label: str(a.label), action }] : [];
  });
}

function diffText(d: unknown): string {
  if (!isRec(d)) return "";
  if (typeof d.summary === "string" && d.summary) return d.summary;
  return d.files_changed ? `${str(d.files_changed)} files (+${str(d.added)}/-${str(d.deleted)})` : "";
}

/** A tree/queue row: first open_sheet is the tap action, the remaining actions become buttons. */
function rowActions(raw: unknown): { action?: Action; trailing: TrailingAction[] } {
  const all = labelled(raw);
  const main = all.findIndex((a) => a.action.kind === "open_sheet");
  const trailing = all.filter((_, i) => i !== main).map((a): TrailingAction => ({ label: a.label, action: a.action }));
  return { action: main >= 0 ? all[main].action : undefined, trailing };
}

function normalizePrimitive(p: Rec, opts: Record<string, Option[]>): Item[] {
  switch (p.type) {
    case "statGrid":
      return [{ type: "statGrid", stats: arr(p.stats).filter(isRec).map((s) => ({ label: str(s.label), value: str(s.value) })) }];
    case "progress":
      return [{ type: "progress", label: str(p.title) || undefined, value: Number(p.value) || 0, max: Number(p.max) || undefined }];
    case "row": {
      const action = normalizeAction(p.action);
      return [{ type: "row", title: str(p.title), subtitle: str(p.subtitle) || undefined, badge: str(p.badge) || undefined, action }];
    }
    case "options":
      if (typeof p.key === "string") opts[p.key] = toOptions(p.options);
      return [];
    case "picker": {
      const valueKey = str(p.value_key) || "value";
      return [{ type: "picker", key: `${str(p.key)}:${valueKey}`, label: str(p.title), value: str(p.value), options: toOptions(p.options), action: normalizeAction(p.action), value_key: valueKey }];
    }
    case "toggle": {
      const valueKey = str(p.value_key) || "value";
      return [{ type: "toggle", key: `${str(p.key)}:${valueKey}`, label: str(p.title), value: p.value === true, disabled: p.disabled === true, action: normalizeAction(p.action), value_key: valueKey }];
    }
    case "filterChips":
      return [{ type: "filterChips", key: "filter", value: str(p.value) || undefined, options: toOptions(p.options) }];
    case "disclosureList":
      return [{ type: "disclosureList", nodes: arr(p.items).filter(isRec).map(toNode) }];
    case "list":
      return arr(p.items).filter(isRec).map((r): Item => {
        const { action, trailing } = rowActions(r.actions);
        return {
          type: "row", title: str(r.title), subtitle: diffText(r.diff) || str(r.at) || undefined,
          badge: str(r.status_label) || str(r.status) || undefined, tone: tone(str(r.status)), action, trailing_actions: trailing,
        };
      });
    case "breadcrumb":
      return [{ type: "breadcrumb", parts: arr(p.items).filter(isRec).map((c) => ({ label: str(c.title), action: normalizeAction(c.action) })) }];
    case "fileTree": {
      const items: Item[] = [{ type: "fileTree", nodes: arr(p.files).filter(isRec).map((f) => ({ path: str(f.path), status: str(f.worktree) || str(f.index) || undefined })) }];
      const summary = diffText(p.diff);
      if (summary) items.push({ type: "row", title: str(p.title) || summary, subtitle: str(p.title) ? summary : undefined });
      return items;
    }
    case "card": {
      const inner: Item[] = [];
      if (p.description) inner.push({ type: "markdown", text: str(p.description) });
      for (const c of arr(p.primitives).filter(isRec)) inner.push(...normalizePrimitive(c, opts));
      return [{ type: "sheet", title: [str(p.title), str(p.status_label)].filter(Boolean).join(" · "), sections: [{ key: str(p.id) || str(p.title), items: inner }] }];
    }
    case "actions":
      return labelled(p.items).map(({ label, action }): Item => ({ type: "button", label, action }));
    case "markdown":
      return [{ type: "markdown", text: str(p.text) }];
    case "diff":
      return [{ type: "diff", text: str(p.text) }];
    case "sheet":
      return [{ type: "sheet", title: str(p.title) || undefined, sections: [{ key: "s", items: arr(p.primitives).filter(isRec).flatMap((c) => normalizePrimitive(c, opts)) }] }];
    default:
      return [];
  }
}

function toOptions(raw: unknown): Option[] {
  return arr(raw).filter(isRec).map((o) => ({ value: str(o.value), label: str(o.label) || str(o.value), source: typeof o.source === "string" ? o.source : undefined }));
}

function toNode(r: Rec): DisclosureNode {
  const { action, trailing } = rowActions(r.actions);
  return {
    key: str(r.id), parent_id: str(r.parent_id) || undefined, title: str(r.title), subtitle: diffText(r.diff) || undefined,
    status: str(r.status) || undefined, badge: str(r.status_label) || undefined, action, trailing_actions: trailing,
  };
}

export function normalizeBlockView(raw: unknown): BlockView {
  if (!isRec(raw)) return { version: 1, title: "", sections: [] };
  if (Array.isArray(raw.sections)) return raw as unknown as BlockView; // sectioned shape
  const opts: Record<string, Option[]> = {};
  const items = arr(raw.primitives).filter(isRec).flatMap((p) => normalizePrimitive(p, opts));
  const sections: Section[] = items.length ? [{ key: str(raw.key) || "main", items }] : [];
  const view: BlockView = { version: 1, title: str(raw.title), sections };
  if (Object.keys(opts).length) view.options = opts;
  return view;
}
