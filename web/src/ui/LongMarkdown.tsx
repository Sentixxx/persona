import { useContext, useMemo } from "react";
import { assistantBlocks, type AssistantBlock } from "../lib/assistant-blocks";
import { AssistantCard, CardItem } from "./AssistantCard";
import { CodeBlock, MAX_RICH_TEXT_CHARS, RichMarkdown, type MarkdownProps } from "./Markdown";
import { ReplyStreaming } from "./ReplyBlocks";
import { longMarkdownBlocks, type LongMarkdownBlock } from "./stream/chunks";

type LongPart =
  | { start: number; card: AssistantBlock }
  | { start: number; code: { lang: string; content: string } }
  | { start: number; text: string };

function groupProse(prose: string, offset: number, blocks: LongMarkdownBlock[], maxGroupChars: number): LongPart[] {
  const parts: LongPart[] = [];
  let start = 0;
  let previous = 0;
  const flush = (next: number) => {
    if (next > start) parts.push({ start: offset + start, text: prose.slice(start, next) });
    start = next;
  };
  for (const block of blocks) {
    if (block.end - start > maxGroupChars) flush(previous);
    if (block.code) {
      parts.push({ start: offset + block.start, code: block.code });
      start = block.end;
    } else if (block.end - block.start > maxGroupChars) {
      flush(block.end);
    }
    previous = block.end;
  }
  flush(prose.length);
  return parts;
}

function longParts(text: string): { parts: LongPart[]; definitions: string } {
  const parts: LongPart[] = [];
  const definitions: string[] = [];
  const addProse = (offset: number, end: number) => {
    const prose = text.slice(offset, end).replace(/\r\n?/g, "\n");
    if (!prose.trim()) return;
    if (prose.length <= MAX_RICH_TEXT_CHARS && !/^ {0,3}\[/m.test(prose)) {
      parts.push({ start: offset, text: prose });
      return;
    }
    const scanned = longMarkdownBlocks(prose, MAX_RICH_TEXT_CHARS);
    for (const definition of scanned.definitions) definitions.push(definition);
    for (const part of groupProse(prose, offset, scanned.blocks, MAX_RICH_TEXT_CHARS)) parts.push(part);
  };
  let start = 0;
  for (const card of assistantBlocks(text)) {
    addProse(start, card.start);
    parts.push({ start: card.start, card });
    start = card.end;
  }
  addProse(start, text.length);
  const prefix = definitions.length ? definitions.join("\n") + "\n\n" : "";
  const maxWithDefinitions = MAX_RICH_TEXT_CHARS - prefix.length;
  if (maxWithDefinitions <= 0 || !prefix) return { parts, definitions: prefix };
  return {
    parts: parts.flatMap((part) => {
      if (!("text" in part) || part.text.length <= maxWithDefinitions ||
          part.text.length > MAX_RICH_TEXT_CHARS || !part.text.includes("[")) return [part];
      const { blocks } = longMarkdownBlocks(part.text, MAX_RICH_TEXT_CHARS);
      return groupProse(part.text, part.start, blocks, maxWithDefinitions);
    }),
    definitions: prefix,
  };
}

export function LongMarkdown({ text, ...props }: MarkdownProps) {
  const { parts, definitions } = useMemo(() => longParts(text), [text]);
  const item = useContext(CardItem);
  const proseClass = `prose-j ${props.small ? "prose-sm" : ""} ${props.compact ? "prose-compact" : ""}`;
  return (
    <ReplyStreaming.Provider value={Boolean(props.streaming)}>
      {parts.map((part) => {
        if ("text" in part) {
          if (part.text.length > MAX_RICH_TEXT_CHARS) {
            return <div key={part.start} className={`${proseClass} whitespace-pre-wrap`}>{part.text}</div>;
          }
          const prefix = part.text.includes("[") && definitions.length + part.text.length <= MAX_RICH_TEXT_CHARS ? definitions : "";
          return <RichMarkdown key={part.start} {...props} text={prefix + part.text} />;
        }
        if ("card" in part) {
          const { card } = part;
          const code = <div className={proseClass}><CodeBlock lang={card.language}><code>{card.raw}</code></CodeBlock></div>;
          return <AssistantCard key={part.start} lang={card.language} code={card.raw} block={!item || item.text === text ? card : undefined} fallback={code} />;
        }
        return <div key={part.start} className={proseClass}><CodeBlock lang={part.code.lang}><code>{part.code.content}</code></CodeBlock></div>;
      })}
    </ReplyStreaming.Provider>
  );
}
