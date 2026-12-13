// Every Persona chat in a panel beside the sidebar (Persona chats › All Persona chats): search them, pick one and go,
// while the chat on the main screen and the sidebar stay as they are. The full page (tags, archiving, many at once) is
// the link at the panel's foot, and a ⌘ / Ctrl click on the sidebar row still opens it. Loaded on the first open.
import { useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { useCloseOnBack } from "../../lib/back-close";
import { pinOrder, usePinnedConversations } from "../../lib/conversation-pins";
import { conversationTitle, groupByDay } from "../../lib/conversations";
import { shortTime } from "../../lib/format";
import { href, navigate, type Route } from "../../lib/router";
import { composing } from "../../lib/send-history";
import { useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { cx, IconButton } from "../../ui/atoms";
import { SEARCH_FOCUS } from "../../ui/SearchField";
import { Icon } from "../../ui/icons";

const WIDTH = 340;
const GAP = 6;

export function AllChatsPopover({ open, onClose, anchor, chats, activeKey, routeOf }: {
  open: boolean;
  onClose: () => void;
  /** The sidebar row it opens from: the panel sits right of the sidebar, level with it. */
  anchor: HTMLElement | null;
  chats: Session[];
  /** The sidebar's open row (`j:<session id>` for a chat), drawn lit. */
  activeKey: string;
  routeOf: (s: Session) => Route;
}) {
  const panel = useRef<HTMLDivElement>(null);
  const input = useRef<HTMLInputElement>(null);
  const leaders = useStore((state) => state.assistant?.leaders);
  const pins = usePinnedConversations();
  const [query, setQuery] = useState("");
  const [at, setAt] = useState(0);
  const [place, setPlace] = useState<{ left: number; top: number; maxHeight: number } | null>(null);
  useCloseOnBack(open, onClose);

  const groups = useMemo(() => {
    const q = query.trim().toLowerCase();
    const shown = q ? chats.filter((s) => `${conversationTitle(s)}\n${s.last_text ?? ""}`.toLowerCase().includes(q)) : chats;
    const byId = new Map(shown.map((chat) => [chat.session_id, chat]));
    const pinned = pinOrder(leaders, pins).flatMap((id) => {
      const chat = byId.get(id);
      if (!chat) return [];
      byId.delete(id);
      return [chat];
    });
    const days = groupByDay([...byId.values()], new Date());
    return pinned.length ? [{ title: t("sidebar.pinned"), items: pinned }, ...days] : days;
  }, [chats, query, leaders, pins]);
  const flat = useMemo(() => groups.flatMap((g) => g.items), [groups]);

  useLayoutEffect(() => {
    if (!open || !anchor) return;
    const side = anchor.closest("[data-sidebar-root]")?.getBoundingClientRect() ?? anchor.getBoundingClientRect();
    const row = anchor.getBoundingClientRect();
    const tall = Math.min(560, innerHeight - 16);
    const top = Math.max(8, Math.min(row.top - 48, innerHeight - tall - 8));
    setPlace({ left: Math.min(side.right + GAP, innerWidth - WIDTH - 8), top, maxHeight: innerHeight - top - 8 });
    setQuery("");
    setAt(0);
  }, [open, anchor]);

  useEffect(() => {
    if (!open) return;
    const away = (e: PointerEvent) => {
      const el = e.target as Node;
      if (!panel.current?.contains(el) && !anchor?.contains(el)) onClose();
    };
    document.addEventListener("pointerdown", away, true);
    return () => document.removeEventListener("pointerdown", away, true);
  }, [open, anchor, onClose]);

  if (!open || !place) return null;
  const go = (s: Session) => {
    navigate(routeOf(s));
    onClose();
  };
  const onKey = (e: React.KeyboardEvent) => {
    if (composing(e.nativeEvent)) return;
    if (e.key === "Escape") {
      e.preventDefault();
      onClose();
    } else if ((e.target as HTMLElement).closest("button")) {
      return;
    } else if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      setAt((i) => Math.max(0, Math.min(flat.length - 1, i + (e.key === "ArrowDown" ? 1 : -1))));
    } else if (e.key === "Enter" && flat[at]) {
      e.preventDefault();
      go(flat[at]);
    }
  };
  let index = -1;
  return createPortal(
    <div
      ref={panel}
      role="dialog"
      aria-label={t("sidebar.all_chats")}
      onKeyDown={onKey}
      data-all-chats
      className="fixed z-50 flex flex-col rounded-card bg-surface shadow-overlay"
      style={{ left: place.left, top: place.top, width: WIDTH, maxHeight: place.maxHeight }}
    >
      {/* the field's 6 px corner: the card's 14 px less the 8 px padding (concentric) */}
      <div className="p-2 pb-1">
        <label className={cx("flex h-8 items-center gap-2 rounded-chip bg-field px-2.5 text-ink-3 pointer-coarse:h-11", SEARCH_FOCUS)}>
          <Icon name="search" size={13} stroke={2} />
          <input
            ref={input}
            autoFocus
            value={query}
            onChange={(e) => {
              setQuery(e.target.value);
              setAt(0);
            }}
            aria-label={t("assistant-history.search_label")}
            placeholder={t("assistant-history.search_placeholder")}
            className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
          />
          {query && (
            <IconButton icon="x" label={t("assistant-history.clear_search")} size={20} iconSize={11}
              className="pointer-coarse:min-h-11 pointer-coarse:min-w-11"
              onClick={() => {
                setQuery("");
                setAt(0);
                input.current?.focus({ preventScroll: true });
              }} />
          )}
        </label>
      </div>
      <div role="listbox" aria-label={t("sidebar.all_chats")} className="min-h-0 flex-1 overflow-y-auto overscroll-contain px-1.5 pb-1.5">
        {groups.map((g) => (
          <div key={g.title} role="group" aria-label={g.title}>
            <div className="px-2 pt-2 pb-1 text-label font-semibold text-ink-3">{g.title}</div>
            {g.items.map((s) => {
              index++;
              const i = index;
              const current = activeKey === `j:${s.session_id}`;
              return (
                <a
                  key={s.session_id}
                  role="option"
                  aria-selected={i === at}
                  aria-current={current ? "page" : undefined}
                  href={href(routeOf(s))}
                  onClick={(e) => {
                    if (e.metaKey || e.ctrlKey || e.shiftKey) return;
                    e.preventDefault();
                    go(s);
                  }}
                  onMouseMove={() => setAt(i)}
                  className={cx("flex h-8 items-center gap-2 rounded-[7px] px-2 text-meta", current ? "bg-hover-2 font-medium text-ink" : i === at ? "bg-hover text-ink" : "text-ink")}
                >
                  <span className="min-w-0 flex-1 truncate">{conversationTitle(s)}</span>
                  <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{shortTime(s.updated_at)}</span>
                </a>
              );
            })}
          </div>
        ))}
        {flat.length === 0 && <p role="status" className="px-2 py-6 text-center text-meta text-ink-3">{t("sidebar.no_match")}</p>}
      </div>
      <a
        href={href({ name: "history" })}
        onClick={(e) => {
          if (e.metaKey || e.ctrlKey) return;
          e.preventDefault();
          navigate({ name: "history" });
          onClose();
        }}
        className="flex h-10 shrink-0 items-center gap-2 border-t border-line px-3.5 text-meta text-ink-2 hover:text-ink"
      >
        <Icon name="list" size={13} stroke={2} />
        <span className="min-w-0 flex-1 truncate">{t("sidebar.all_chats")}</span>
        <Icon name="chevronRight" size={12} stroke={2.2} />
      </a>
    </div>,
    document.body,
  );
}
