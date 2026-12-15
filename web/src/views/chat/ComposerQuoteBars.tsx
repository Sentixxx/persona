// Pending quotes and comments need their own bar only while composing with them.
import { useCallback, useEffect, useRef, useState } from "react";
import { t } from "../../i18n";
import { readElementBounds, sameBounds } from "../../lib/comment-marks";
import { cancelNote, setCommentImages, setNote, type CommentImage, type CommentImagePicker, type DraftQuote } from "../../lib/drafts";
import { clock } from "../../lib/format";
import { plainMarkdown } from "../../lib/plain-markdown";
import { cx, EASE } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import type { CommentBarAnchor, CommentBarBounds } from "./CommentBar";
import { CommentBarOverlay, preloadCommentBar } from "./CommentBarOverlay";
import { CommentsPopover, goToComment } from "./CommentCard";

/** "Quoting Persona · 16:45" / "Quoting task "…" · 16:45": who said it, or which task, and when, as far as is known. */
export function quoteSource(q: DraftQuote): string {
  if (q.task) return [t("chat-quote.quoting_task", { title: q.task.title }), clock(q.ts)].filter(Boolean).join(" · ");
  return [q.from ? t("chat-quote.quoting_from", { name: q.from }) : t("chat-quote.quoting"), clock(q.ts)].filter(Boolean).join(" · ");
}

/** The quote waiting above the composer's input. */
export function QuoteBar({ quote, onRemove }: { quote: DraftQuote; onRemove: () => void }) {
  const summary = plainMarkdown(quote.text) || quote.text.trim();
  return (
    <div
      className="flex min-w-0 items-start gap-2 rounded-[10px] bg-inset py-1.5 pr-1 pl-2 shadow-hairline"
      title={quote.task ? `${quote.task.title}\n${quote.text}` : quote.text}
      aria-label={t("chat-quote.quoted_message")}
      style={{ animation: `pop-in 180ms ${EASE} both` }}
    >
      <span aria-hidden className="w-[3px] shrink-0 self-stretch rounded-full bg-accent" />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5 py-px">
        <span className="flex min-w-0 items-center gap-1 text-[11.5px] font-medium whitespace-nowrap text-ink-3">
          <Icon name={quote.task ? "check" : "quote"} size={12} className="shrink-0" />
          <span className="min-w-0 truncate">{quoteSource(quote)}</span>
        </span>
        {summary && <span className="line-clamp-2 text-[12.5px] leading-[1.5] text-ink-2 [overflow-wrap:anywhere]">{summary}</span>}
      </div>
      <button
        type="button"
        aria-label={t("chat-quote.remove")}
        title={t("chat-quote.remove")}
        onClick={onRemove}
        className="flex size-6 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink-2"
      >
        <Icon name="x" size={12} stroke={2.4} />
      </button>
    </div>
  );
}

/** Everything waiting above the input: the message quote (at most one), then a single compact chip for all comments. */
export function QuoteBars({ draftKey, quotes, onRemove, onAddCommentImages }: {
  draftKey?: string; quotes: readonly DraftQuote[]; onRemove: (id: string) => void; onAddCommentImages?: CommentImagePicker;
}) {
  const messageQuotes = quotes.filter((q) => !q.comment);
  const comments = quotes.filter((q) => q.comment);
  return (
    <div className="relative flex flex-col gap-1.5 px-0.5 pt-0.5" data-quotes>
      {messageQuotes.map((q) => (
        <QuoteBar key={q.id} quote={q} onRemove={() => onRemove(q.id!)} />
      ))}
      {comments.length > 0 && <CommentsChip draftKey={draftKey} comments={comments} onRemove={onRemove} onAddImages={onAddCommentImages} />}
    </div>
  );
}

function readChipPaneBounds(chip: HTMLElement | null): CommentBarBounds | null {
  if (!chip) return null;
  const pane = chip.closest("[data-chat-pane]");
  const scroller = pane?.querySelector("[data-chat-scroll]");
  const scrollBounds = readElementBounds(scroller);
  if (scrollBounds) return scrollBounds;
  const paneBounds = readElementBounds(pane);
  if (paneBounds) return paneBounds;
  const dock = chip.closest("[data-chat-dock]");
  const dockBounds = readElementBounds(dock);
  if (dockBounds) {
    const chipRect = chip.getBoundingClientRect();
    const bottom = chipRect.top > 0 ? chipRect.top : dockBounds.bottom;
    return { left: dockBounds.left, top: 0, right: dockBounds.right, bottom };
  }
  return null;
}

/** Single compact `"N comments"` chip above the composer; clicking opens a popover list to jump to a pin, edit a note, or remove one. */
function CommentsChip({ draftKey, comments, onRemove, onAddImages }: {
  draftKey?: string; comments: readonly DraftQuote[]; onRemove: (id: string) => void; onAddImages?: CommentImagePicker;
}) {
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<{
    id: string; n: number; context: string; originalBody: string; originalImages?: readonly CommentImage[]; anchor: CommentBarAnchor | null;
  } | null>(null);
  const [paneBounds, setPaneBounds] = useState<CommentBarBounds | null>(null);
  const editedQuote = editing && comments.find((q) => q.id === editing.id);
  const chipRef = useRef<HTMLButtonElement>(null);
  const popRef = useRef<HTMLDivElement>(null);

  const syncPaneBounds = useCallback(() => {
    const next = readChipPaneBounds(chipRef.current);
    setPaneBounds((prev) => (sameBounds(prev, next) ? prev : next));
  }, []);

  useEffect(() => {
    if (editing && !editedQuote) setEditing(null);
  }, [editing, editedQuote]);

  useEffect(() => {
    if (!editing) return;
    syncPaneBounds();
    const chip = chipRef.current;
    const container = chip?.closest("[data-chat-pane]") ?? chip?.closest("[data-chat-dock]") ?? null;
    const scroller = container?.querySelector("[data-chat-scroll]") ?? null;
    const ro = typeof ResizeObserver !== "undefined" ? new ResizeObserver(syncPaneBounds) : null;
    if (ro && container) ro.observe(container);
    if (ro && scroller) ro.observe(scroller);
    window.addEventListener("resize", syncPaneBounds);
    return () => {
      ro?.disconnect();
      window.removeEventListener("resize", syncPaneBounds);
    };
  }, [editing, syncPaneBounds]);

  const dismissCleanup = useRef<(() => void) | null>(null);
  const close = () => {
    dismissCleanup.current?.();
    dismissCleanup.current = null;
    setOpen(false);
  };
  const armDismissal = () => {
    dismissCleanup.current?.();
    const onDown = (e: PointerEvent) => {
      if (!(e.target instanceof Node)) return;
      if (chipRef.current?.contains(e.target) || popRef.current?.contains(e.target)) return;
      close();
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      close();
      chipRef.current?.focus({ preventScroll: true });
    };
    document.addEventListener("pointerdown", onDown, true);
    window.addEventListener("keydown", onKey, true);
    dismissCleanup.current = () => {
      document.removeEventListener("pointerdown", onDown, true);
      window.removeEventListener("keydown", onKey, true);
    };
  };
  useEffect(() => () => dismissCleanup.current?.(), []);

  if (!comments.length) return null;

  const label = t("chat-comments.count", { count: comments.length });
  const popover = open ? (
    <CommentsPopover
      draftKey={draftKey}
      comments={comments}
      chipRef={chipRef}
      popRef={popRef}
      onClose={close}
      onRemove={onRemove}
      onEdit={(q, n, context) => {
        const r = chipRef.current?.getBoundingClientRect();
        const c = q.comment!;
        close();
        syncPaneBounds();
        setEditing({
          id: q.id!,
          n,
          context,
          originalBody: c.body,
          originalImages: q.images,
          anchor: r && (r.width > 0 || r.height > 0) ? { x: (r.left + r.right) / 2, top: r.top, bottom: r.bottom } : null,
        });
      }}
    />
  ) : null;

  return (
    <div className="flex items-center px-0.5 pt-0.5" data-comment-chip-row>
      <button
        ref={chipRef}
        type="button"
        data-comment-chip
        aria-expanded={open}
        aria-haspopup="dialog"
        onClick={() => {
          if (open) close();
          else {
            if (draftKey) void preloadCommentBar().catch(() => {});
            armDismissal();
            setOpen(true);
          }
          // Edits are live-persisted to the quote store via onDraftChange, so closing the editor keeps any typed note.
          setEditing(null);
        }}
        className="inline-flex h-7 max-w-full items-center gap-1.5 rounded-full bg-accent-tint px-2.5 text-[12px] font-medium whitespace-nowrap text-accent-ink transition-[filter,transform] duration-150 hover:brightness-95 active:scale-[0.98] dark:hover:brightness-110"
        style={{ animation: `pop-in 160ms ${EASE} both` }}
      >
        <Icon name="chat" size={12} className="shrink-0" />
        <span className="tabular-nums">{label}</span>
        <Icon name="chevron" size={11} className={cx("shrink-0 transition-transform duration-150", open && "rotate-180")} />
      </button>
      {popover}
      {editing && editedQuote && draftKey && (
        <CommentBarOverlay
          key={editing.id}
          anchor={editing.anchor}
          bounds={paneBounds}
          number={editing.n}
          context={editing.context}
          showContextOnDesktop
          initialValue={editing.originalBody}
          images={editedQuote.images}
          onAddImages={onAddImages && !editedQuote.comment?.spot && !editedQuote.comment?.element
            ? (files, signal) => onAddImages(editing.id, files, signal) : undefined}
          onRemoveImage={(id) => setCommentImages(draftKey, editing.id, (images) => images.filter((image) => image.id !== id))}
          autoFocus
          captureEscape
          onJumpToSource={
            editedQuote.comment?.anchor || editedQuote.comment?.image || editedQuote.comment?.file || editedQuote.comment?.spot || editedQuote.comment?.element
              ? () => {
                  const [mid, ...sid] = draftKey.split("/");
                  const jumped = goToComment(editedQuote, { mid, sid: sid.join("/") });
                  if (jumped && editedQuote.comment?.image) setEditing(null);
                }
              : undefined
          }
          onDraftChange={(next) => {
            setNote(draftKey, editing.id, next, true);
          }}
          onSave={(body) => {
            setNote(draftKey, editing.id, body, true);
            setEditing(null);
          }}
          onCancel={() => {
            cancelNote(draftKey, editing.id, editing.originalBody, editing.originalImages);
            setEditing(null);
          }}
          onDismiss={() => setEditing(null)}
          onYield={() => setEditing(null)}
          onDelete={() => {
            onRemove(editing.id);
            setEditing(null);
          }}
          ariaLabel={t("chat-comments.note_label", { n: editing.n })}
        />
      )}
    </div>
  );
}
