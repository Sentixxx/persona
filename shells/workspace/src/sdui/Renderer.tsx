import { Fragment, useState, type ReactNode } from "react";
import type { Action, BlockView, Item, Section, Tone } from "../types";
import { buildTree } from "../tree";
import { parseDiff, parseInline, parseMarkdown } from "./markdown";

export interface Ctx {
  onAction: (a: Action, form?: Record<string, unknown>) => void;
  state: Record<string, unknown>; // local picker/toggle/chip state
  setState: (key: string, v: unknown) => void;
  /** Reload the enclosing block from another source (filter chips that carry a `source`). */
  reloadFrom?: (source: string) => void;
}

const toneCls = (t?: Tone) => (t ? ` tone-${t}` : "");
const statusTone = (s?: string): Tone => (!s ? "neutral" : /run|ok|done|online|good/i.test(s) ? "good" : /wait|pend|warn/i.test(s) ? "warn" : /fail|err|bad/i.test(s) ? "bad" : "neutral");

export function BlockRenderer({ view, ctx }: { view: BlockView; ctx: Ctx }) {
  return (
    <div className="block-body">
      {view.subtitle && <p className="muted small">{view.subtitle}</p>}
      {view.sections?.map((s) => <SectionView key={s.key} section={s} ctx={ctx} />)}
    </div>
  );
}

export function SectionView({ section, ctx }: { section: Section; ctx: Ctx }) {
  return (
    <section className="sec">
      {section.title && <h4 className="sec-title">{section.title}</h4>}
      {section.items?.map((it, i) => <ItemView key={i} item={it} ctx={ctx} />)}
    </section>
  );
}

function Btn({ label, action, tone, ctx, small }: { label: string; action: Action; tone?: Tone; ctx: Ctx; small?: boolean }) {
  return <button className={`btn${small ? " sm" : ""}${toneCls(tone)}`} onClick={(e) => { e.stopPropagation(); ctx.onAction(action); }}>{label}</button>;
}

export function ItemView({ item, ctx }: { item: Item; ctx: Ctx }): ReactNode {
  switch (item.type) {
    case "statGrid":
      return <div className="stat-grid">{item.stats.map((s, i) => <div key={i} className={`stat${toneCls(s.tone)}`}><b>{s.value}</b><span>{s.label}</span></div>)}</div>;
    case "progress": {
      const pct = Math.max(0, Math.min(100, (item.value / (item.max || 100)) * 100));
      return <div className="progress"><div className="row-line"><span>{item.label}</span><span className="muted">{Math.round(pct)}%</span></div><div className="bar"><i className={toneCls(item.tone)} style={{ width: `${pct}%` }} /></div></div>;
    }
    case "metric":
      return <div className="metric"><span className="muted">{item.label}</span><b>{item.value}</b>{item.delta && <em className={toneCls(item.tone)}>{item.delta}</em>}</div>;
    case "row":
      return (
        <div className={`row${item.action ? " tappable" : ""}`} role={item.action ? "button" : undefined} tabIndex={item.action ? 0 : undefined}
          onClick={() => item.action && ctx.onAction(item.action)} onKeyDown={(e) => { if (item.action && e.key === "Enter") ctx.onAction(item.action); }}>
          <div className="row-main"><div className="row-title">{item.title}</div>{item.subtitle && <div className="muted small">{item.subtitle}</div>}</div>
          {item.badge && <span className={`badge${toneCls(item.tone)}`}>{item.badge}</span>}
          <div className="row-actions">{item.trailing_actions?.map((t, i) => <Btn key={i} small {...t} ctx={ctx} />)}</div>
        </div>
      );
    case "markdown":
      return <MarkdownView text={item.text} />;
    case "breadcrumb":
      return <nav className="crumbs">{item.parts.map((p, i) => <Fragment key={i}>{i > 0 && <span className="muted">›</span>}{p.action ? <a href="#" onClick={(e) => { e.preventDefault(); ctx.onAction(p.action!); }}>{p.label}</a> : <span>{p.label}</span>}</Fragment>)}</nav>;
    case "fileTree":
      return <ul className="files">{item.nodes.map((n) => <li key={n.path}><span className={`fs fs-${n.status || "-"}`}>{n.status || "·"}</span><code>{n.path}</code></li>)}</ul>;
    case "diff":
      return <pre className="diff">{parseDiff(item.text).map((l, i) => <div key={i} className={`dl dl-${l.kind}`}>{l.text || " "}</div>)}</pre>;
    case "button":
      return <Btn label={item.label} action={item.action} tone={item.tone} ctx={ctx} />;
    case "empty":
      return <div className="empty"><b>{item.title}</b>{item.subtitle && <p className="muted">{item.subtitle}</p>}</div>;
    case "disclosureList":
      return <DisclosureList nodes={item.nodes} ctx={ctx} />;
    case "sheet":
      return <div className="inline-sheet">{item.title && <h4>{item.title}</h4>}{item.sections.map((s) => <SectionView key={s.key} section={s} ctx={ctx} />)}</div>;
    case "picker": {
      const v = (ctx.state[item.key] as string) ?? item.value ?? "";
      return <label className="field"><span>{item.label}</span><select value={v} onChange={(e) => { ctx.setState(item.key, e.target.value); if (item.action) ctx.onAction(item.action, { [item.value_key ?? item.key]: e.target.value }); }}>{item.options.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}</select></label>;
    }
    case "toggle": {
      const v = (ctx.state[item.key] as boolean) ?? item.value;
      return <label className="switch"><span>{item.label}</span><input type="checkbox" role="switch" checked={v} disabled={item.disabled} onChange={(e) => { ctx.setState(item.key, e.target.checked); if (item.action) ctx.onAction(item.action, { [item.value_key ?? item.key]: e.target.checked }); }} /></label>;
    }
    case "filterChips": {
      const v = (ctx.state[item.key] as string) ?? item.value ?? item.options[0]?.value;
      return <div className="chips">{item.options.map((o) => <button key={o.value} className={`chip${v === o.value ? " on" : ""}`} onClick={() => { ctx.setState(item.key, o.value); if (o.source) ctx.reloadFrom?.(o.source); }}>{o.label}</button>)}</div>;
    }
    case "form":
      return <FormView item={item} ctx={ctx} />;
    default:
      return null;
  }
}

function FormView({ item, ctx }: { item: Extract<Item, { type: "form" }>; ctx: Ctx }) {
  const [vals, setVals] = useState<Record<string, string>>({});
  return (
    <form className="form" onSubmit={(e) => { e.preventDefault(); ctx.onAction(item.submit.action, vals); }}>
      {item.title && <h4>{item.title}</h4>}
      {item.fields.map((f) => <label key={f.key} className="field"><span>{f.label}</span><input value={vals[f.key] ?? ""} placeholder={f.placeholder} onChange={(e) => setVals({ ...vals, [f.key]: e.target.value })} /></label>)}
      <button className="btn primary" type="submit">{item.submit.label}</button>
    </form>
  );
}

function MarkdownView({ text }: { text: string }) {
  const inline = (s: string) => parseInline(s).map((p, i) => p.k === "b" ? <strong key={i}>{p.s}</strong> : p.k === "i" ? <em key={i}>{p.s}</em> : p.k === "code" ? <code key={i}>{p.s}</code> : <Fragment key={i}>{p.s}</Fragment>);
  return (
    <div className="md">
      {parseMarkdown(text).map((b, i) => b.t === "h" ? <h5 key={i} className={`h${b.level}`}>{inline(b.text)}</h5>
        : b.t === "p" ? <p key={i}>{inline(b.text)}</p>
        : b.t === "ul" ? <ul key={i}>{b.items.map((x, j) => <li key={j}>{inline(x)}</li>)}</ul>
        : <pre key={i}>{b.text}</pre>)}
    </div>
  );
}

function DisclosureList({ nodes, ctx }: { nodes: Extract<Item, { type: "disclosureList" }>["nodes"]; ctx: Ctx }) {
  const [open, setOpen] = useState<Record<string, boolean>>({});
  const rows = buildTree(nodes, open);
  return (
    <div className="tree" role="tree">
      {rows.map(({ node, depth, hasChildren, expanded }) => (
        <div key={node.key} className="row tree-row" role="treeitem" aria-expanded={hasChildren ? expanded : undefined} style={{ paddingLeft: 8 + depth * 18 }}>
          <button className="twisty" aria-label={expanded ? "Collapse" : "Expand"} disabled={!hasChildren} onClick={() => setOpen({ ...open, [node.key]: !expanded })}>{hasChildren ? (expanded ? "▾" : "▸") : "·"}</button>
          <div className={`row-main${node.action ? " tappable" : ""}`} onClick={() => node.action && ctx.onAction(node.action)}>
            <div className="row-title">{node.title}</div>
            {node.subtitle && <div className="muted small">{node.subtitle}</div>}
          </div>
          {node.status && <span className={`dot${toneCls(statusTone(node.status))}`} title={node.status} />}
          {node.badge && <span className="badge">{node.badge}</span>}
          <div className="row-actions">{node.trailing_actions?.map((t, i) => <Btn key={i} small {...t} ctx={ctx} />)}</div>
        </div>
      ))}
    </div>
  );
}
