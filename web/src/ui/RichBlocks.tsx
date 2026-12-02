// Two small fenced blocks a reply can draw instead of code (docs/web/web.md, "Steps and metrics blocks"):
//
//   ```steps                         ```metrics
//   - [x] Read the logs | 2 files    Revenue: $12.4k (+8% good)
//   - [~] Fix the parser             Errors: 3 (-2)
//   - [!] Deploy | waiting on CI     Uptime: 99.9%
//   - [ ] Write the release note     ```
//   ```
//
// Both are read line by line; a line that does not read is skipped, and a block with no line that reads stays code
// (renderPre in Markdown.tsx). A reply still being written therefore shows code until its first line is complete, then
// the block, which grows a row at a time. Nothing here is guessed: a step's state is its marker; a delta is neutral
// unless its author marks it `good` or `bad`, and its arrow only says which way it went.
import { Fragment, type ReactNode } from "react";
import { t } from "../i18n";
import { Icon } from "./icons";

/** The fenced blocks drawn here. */
export const RICH_LANGUAGES = ["steps", "metrics"];

export type StepStatus = "done" | "active" | "error" | "todo";
export interface Step {
  status: StepStatus;
  title: string;
  note: string;
}

const STEP_MARKS: Record<string, StepStatus> = { x: "done", X: "done", "~": "active", "*": "active", "!": "error", " ": "todo" };
// An optional list marker ("- ", "* ", "+ ", "1. ", "1) "), the state in brackets, then the text.
const STEP_LINE = /^\s*(?:(?:[-*+]|\d{1,9}[.)])\s+)?\[([xX~*! ])\]\s+(\S.*)$/;
// An optional list marker, the label up to the first colon (ASCII and a space, or full-width), the value, an optional "(delta)" at its end.
const METRIC_LINE = /^\s*(?:(?:[-*+]|\d{1,9}[.)])\s+)?([^:：]*[^\s:：])\s*(?::\s+|：\s*)(\S.*)$/;
const DELTA = /^(.*\S)\s+\(([^()]+)\)$/;

/** Splits at the first `|` not written `\|`, and writes each `\|` back as `|`. */
function splitNote(text: string): [string, string] {
  const at = text.search(/(?<!\\)\|/);
  const unescape = (s: string) => s.replace(/\\\|/g, "|").trim();
  return at < 0 ? [unescape(text), ""] : [unescape(text.slice(0, at)), unescape(text.slice(at + 1))];
}

/** A ```steps block's rows, or null when no line reads. */
export function parseSteps(code: string): Step[] | null {
  const steps: Step[] = [];
  for (const line of code.split("\n")) {
    const m = STEP_LINE.exec(line);
    if (!m) continue;
    const [title, note] = splitNote(m[2]);
    if (title) steps.push({ status: STEP_MARKS[m[1]], title, note });
  }
  return steps.length ? steps : null;
}

export type Trend = "up" | "down" | "flat";
/** Whether a delta is good or bad news: only what its author wrote (a last word `good` / `bad`), never guessed. */
export type Tone = "good" | "bad" | "neutral";
export interface Metric {
  label: string;
  value: string;
  /** The delta as shown, without its tone word. */
  delta: string;
  trend: Trend;
  tone: Tone;
}

// A delta's last word, when it is `good` or `bad` (any case): its tone, not shown.
const TONE = /^(.*?)\s*\b(good|bad)$/i;

/** A delta's text and tone: `-2 good` → ["-2", "good"]; without a tone word, neutral. */
export function toneOf(delta: string): [string, Tone] {
  const m = TONE.exec(delta.trim());
  return m ? [m[1].trim(), m[2].toLowerCase() as Tone] : [delta.trim(), "neutral"];
}

/** A delta's direction, by its leading sign only (a minus may be written - or −). */
export function trendOf(delta: string): Trend {
  const s = delta.trimStart();
  return s.startsWith("+") ? "up" : s.startsWith("-") || s.startsWith("−") ? "down" : "flat";
}

/** A ```metrics block's tiles, or null when no line reads. */
export function parseMetrics(code: string): Metric[] | null {
  const metrics: Metric[] = [];
  for (const line of code.split("\n")) {
    const m = METRIC_LINE.exec(line);
    if (!m) continue;
    const label = m[1].trim();
    const rest = m[2].trim();
    const d = DELTA.exec(rest);
    const value = d ? d[1] : rest;
    const [delta, tone] = d ? toneOf(d[2]) : ["", "neutral" as Tone];
    metrics.push({ label, value, delta, trend: delta ? trendOf(delta) : "flat", tone: delta ? tone : "neutral" });
  }
  return metrics.length ? metrics : null;
}

/** A row's text with its `code` spans drawn as inline code; everything else stays as written. */
export function InlineText({ text }: { text: string }) {
  const parts: ReactNode[] = [];
  const re = /(`+)([^`]|[^`][\s\S]*?[^`])\1(?!`)/g;
  let last = 0;
  for (let m = re.exec(text); m; m = re.exec(text)) {
    if (m.index > last) parts.push(text.slice(last, m.index));
    parts.push(<code key={m.index}>{m[2]}</code>);
    last = m.index + m[0].length;
  }
  if (last < text.length) parts.push(text.slice(last));
  return <>{parts.map((p, i) => <Fragment key={i}>{p}</Fragment>)}</>;
}

const STATUS_LABEL: Record<StepStatus, () => string> = {
  done: () => t("ui-markdown.step_done"),
  active: () => t("ui-markdown.step_active"),
  error: () => t("ui-markdown.step_error"),
  todo: () => t("ui-markdown.step_todo"),
};

function StepMark({ status }: { status: StepStatus }) {
  const label = STATUS_LABEL[status]();
  const ring = "flex size-[18px] shrink-0 items-center justify-center rounded-full";
  return (
    <span role="img" aria-label={label} title={label} className="relative z-[1] mt-[2px] flex">
      {status === "done" ? (
        <span className={`${ring} bg-green text-surface`}>
          <Icon name="check" size={11} stroke={3} />
        </span>
      ) : status === "error" ? (
        <span className={`${ring} bg-red text-surface text-[11px] leading-none font-bold`}>!</span>
      ) : status === "active" ? (
        <span className={`${ring} bg-accent-tint`}>
          <span className="size-2 rounded-full bg-accent motion-safe:animate-pulse" />
        </span>
      ) : (
        <span className={`${ring} border-[1.5px] border-line-strong bg-surface`} />
      )}
    </span>
  );
}

/** A ```steps block: the rows top to bottom, each with its state's mark, joined by a thin line. */
export function StepsBlock({ steps }: { steps: Step[] }) {
  return (
    <div className="md-steps" role="list" aria-label={t("ui-markdown.steps")} data-rich-block="steps">
      {steps.map((s, i) => (
        <div key={i} role="listitem" className="relative flex gap-2.5 pb-2.5 last:pb-0" data-status={s.status}>
          {i < steps.length - 1 && <span aria-hidden className="absolute top-[22px] bottom-[2px] left-[8.25px] w-[1.5px] rounded-full bg-line" />}
          <StepMark status={s.status} />
          <div className="min-w-0 flex-1">
            <div className={s.status === "todo" ? "text-ink-2" : s.status === "error" ? "font-medium text-red" : s.status === "active" ? "font-medium text-ink" : "text-ink"}>
              <InlineText text={s.title} />
            </div>
            {s.note && (
              <div className="text-[0.9em] text-ink-3">
                <InlineText text={s.note} />
              </div>
            )}
          </div>
        </div>
      ))}
    </div>
  );
}

// Columns: up to 4 tiles one row, 5–6 three a row, more four a row; a narrow column (under 28rem) two a row.
const WIDE_COLUMNS = ["", "@md:grid-cols-1", "@md:grid-cols-2", "@md:grid-cols-3", "@md:grid-cols-4"];
export function metricColumns(n: number): number {
  return n <= 4 ? n : n <= 6 ? 3 : 4;
}

const TONE_CLASS: Record<Tone, string> = { good: "text-green", bad: "text-red", neutral: "text-ink-3" };
const TONE_LABEL: Record<Tone, (() => string) | undefined> = { good: () => t("ui-markdown.metric_good"), bad: () => t("ui-markdown.metric_bad"), neutral: undefined };

/** A delta: an arrow for its direction (neutral, from its sign), its text in its author's tone, the tone spelled out for
 *  screen readers (color alone does not say it). */
function Delta({ m }: { m: Metric }) {
  const tone = TONE_LABEL[m.tone]?.();
  return (
    <span className={`inline-flex items-baseline gap-0.5 text-label font-medium tabular-nums ${TONE_CLASS[m.tone]}`} data-tone={m.tone} data-trend={m.trend}>
      {m.trend !== "flat" && (
        <span aria-hidden className="self-center text-ink-3">
          <Icon name={m.trend === "up" ? "arrowUp" : "arrowDown"} size={11} stroke={2.4} />
        </span>
      )}
      {m.delta}
      {tone && <span className="sr-only"> ({tone})</span>}
    </span>
  );
}

/** A ```metrics block: a grid of tiles, each its label, its value large, and its delta (Delta). */
export function MetricsBlock({ metrics }: { metrics: Metric[] }) {
  const wide = metricColumns(metrics.length);
  return (
    <div className="md-metrics @container" data-rich-block="metrics">
      <dl className={`m-0 grid gap-2 ${wide === 1 ? "grid-cols-1" : "grid-cols-2"} ${WIDE_COLUMNS[wide]}`}>
        {metrics.map((m, i) => (
          <div key={i} className="flex min-w-0 flex-col gap-0.5 rounded-[10px] bg-inset px-3 py-2.5 shadow-hairline">
            <dt className="truncate text-label text-ink-3" title={m.label}>
              <InlineText text={m.label} />
            </dt>
            <dd className="m-0 flex min-w-0 flex-wrap items-baseline gap-x-1.5">
              <span className="text-[1.35em] leading-tight font-semibold tabular-nums text-ink [overflow-wrap:anywhere]">
                <InlineText text={m.value} />
              </span>
              {m.delta && <Delta m={m} />}
            </dd>
          </div>
        ))}
      </dl>
    </div>
  );
}

/** The block a ```steps or ```metrics fence draws, or `fallback` (its code block) when no line reads. */
export function RichBlock({ lang, code, fallback }: { lang: string; code: string; fallback: ReactNode }) {
  if (lang === "steps") {
    const steps = parseSteps(code);
    return steps ? <StepsBlock steps={steps} /> : <>{fallback}</>;
  }
  const metrics = parseMetrics(code);
  return metrics ? <MetricsBlock metrics={metrics} /> : <>{fallback}</>;
}
