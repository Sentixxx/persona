import { useId, useState } from "react";
import { t } from "../../i18n";
import { feedNotice, type FeedItem } from "../../lib/feed";
import { openTask } from "../../lib/handoff";
import { cx } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

export function FeedNotice({ item, title }: { item: FeedItem; title?: string }) {
  const text = feedNotice(item);
  if (!text) return null;
  const ref = item.ref;
  if (!text.includes("\n") && text.length <= 60 && !ref) {
    return (
      <p data-testid="feed-notice" className="px-6 text-center text-label text-ink-2 [overflow-wrap:anywhere]">
        {text}
      </p>
    );
  }
  return <FeedNoticeCard text={text} title={title} onOpenTask={title !== undefined && ref ? () => openTask(ref) : undefined} />;
}

function NoticeChevron({ open, className }: { open: boolean; className?: string }) {
  return (
    <Icon
      name="chevronRight"
      size={12}
      stroke={2.2}
      className={cx("shrink-0 text-ink-3 motion-safe:transition-transform duration-200", className)}
      style={{ transform: open ? "rotate(90deg)" : "none" }}
    />
  );
}

function FeedNoticeCard({ text, title, onOpenTask }: { text: string; title?: string; onOpenTask?: () => void }) {
  const [open, setOpen] = useState(false);
  const bodyId = useId();
  const newline = text.indexOf("\n");
  const firstLine = newline >= 0 ? text.slice(0, newline).trim() : "";
  const body = newline >= 0 ? text.slice(newline + 1).trim() : text;
  const header = firstLine || title;
  const toggle = () => setOpen((open) => !open);
  const toggleFromText = () => {
    if (!window.getSelection()?.toString()) toggle();
  };
  const cardClass = "flex w-full items-start gap-2 rounded-card bg-inset px-3 py-2 text-left shadow-hairline";
  const bodyClass = cx(
    "min-w-0 select-text whitespace-pre-wrap text-tree-row leading-relaxed text-ink-2 [overflow-wrap:anywhere]",
    !open && "line-clamp-4",
  );
  const headerClass = cx(
    "min-w-0 text-left text-tree-row leading-snug font-medium text-ink [overflow-wrap:anywhere]",
    !open && "truncate",
  );

  if (!header) {
    return (
      <button type="button" data-testid="feed-notice" aria-expanded={open} aria-controls={bodyId} onClick={toggleFromText} className={cardClass}>
        <Icon name="info" size={13} className="mt-1 shrink-0 text-ink-3" />
        <span id={bodyId} className={cx(bodyClass, "flex-1")}>{body}</span>
        <NoticeChevron open={open} className="mt-1" />
      </button>
    );
  }

  return (
    <div data-testid="feed-notice" className={cardClass}>
      <Icon name="info" size={13} className="mt-1 shrink-0 text-ink-3" />
      <div className="flex min-w-0 flex-1 flex-col gap-1">
        <div className="flex min-w-0 items-start gap-1.5">
          {onOpenTask ? (
            <>
              <button type="button" onClick={onOpenTask} className={cx(headerClass, "hover:underline")}>
                {header}
              </button>
              <button
                type="button"
                aria-expanded={open}
                aria-controls={bodyId}
                aria-label={t("assistant-assistantchat.details")}
                onClick={toggle}
                className="flex min-w-6 flex-1 items-center justify-end pt-0.5 text-ink-3 hover:text-ink"
              >
                <NoticeChevron open={open} />
              </button>
            </>
          ) : (
            <button
              type="button"
              aria-expanded={open}
              aria-controls={bodyId}
              onClick={toggle}
              className="flex w-full min-w-0 items-start justify-between gap-2 text-left"
            >
              <span className={cx(headerClass, "flex-1")}>{header}</span>
              <NoticeChevron open={open} className="mt-0.5" />
            </button>
          )}
        </div>
        <p id={bodyId} onClick={toggleFromText} className={cx(bodyClass, "cursor-pointer")}>
          {body}
        </p>
      </div>
    </div>
  );
}
