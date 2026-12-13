import { t } from "../../i18n";
import type { DraftQuote } from "../../lib/drafts";
import { plainMarkdown } from "../../lib/plain-markdown";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { whereOf } from "./CommentCard";

export function previewExcerpt(quote: DraftQuote): string {
  if (quote.comment) return whereOf(quote.comment) || quote.text.replace(/\s+/g, " ").trim();
  if (quote.task) return t("chat-quote.task_title", { title: quote.task.title });
  return (plainMarkdown(quote.text) || quote.text).replace(/\s+/g, " ").trim();
}

export function QuotePreview({ quote, className }: { quote: DraftQuote; className?: string }) {
  const excerpt = previewExcerpt(quote);
  const note = quote.comment?.body.trim();
  return (
    <div className={cx("flex min-w-0 items-center gap-1.5 text-tree-row leading-snug", className)}
      data-comment-preview={quote.comment ? "" : undefined} data-quote-preview={quote.comment ? undefined : ""}>
      <Icon name={quote.task ? "check" : "quote"} size={12} className="shrink-0 text-ink-3" />
      {excerpt && (
        <span data-comment-preview-excerpt={quote.comment ? "" : undefined} className={cx("min-w-0 truncate text-accent-ink", note && "max-w-[10em]")}>{excerpt}</span>
      )}
      {note && <span className="min-w-0 truncate text-ink" data-comment-preview-note>{note}</span>}
    </div>
  );
}
