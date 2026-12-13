// Adaptive in-page table of contents and declarative chapter grouping for long Settings pages.
// Keeps a single invariant React subtree around page content so resizing across the wide/narrow
// threshold or mounting async chapters never remounts child forms or loses unsaved input.
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  type ReactNode,
  type RefObject,
} from "react";
import { t } from "../../i18n";
import { cx } from "../../ui/atoms";
import { scrollBehavior } from "../../ui/stream/motion";
import { useSidewaysRow } from "../../ui/use-sideways-row";

/** Minimum scroller inner width (px) to render the sticky right-rail outline beside the 760px form column. */
export const TOC_WIDE_MIN_WIDTH = 1040;
/** Minimum mounted chapters required before showing any in-page TOC chrome. */
export const TOC_MIN_CHAPTERS = 3;

export type TocMode = "none" | "pills" | "rail";

export interface TocChapter {
  id: string;
  title: string;
  element: HTMLElement;
}

interface TocContextValue {
  mode: TocMode;
  chapters: readonly TocChapter[];
  activeId: string | null;
  register: (entry: TocChapter) => () => void;
  scrollTo: (id: string) => void;
}

const NOOP_CONTEXT: TocContextValue = {
  mode: "none",
  chapters: [],
  activeId: null,
  register: () => () => {},
  scrollTo: () => {},
};

const SettingsTocContext = createContext<TocContextValue>(NOOP_CONTEXT);

const CLICK_LOCK_MS = 550;
const RAIL_THRESHOLD_OFFSET = 56;
const PILLS_THRESHOLD_OFFSET = 88;
const RAIL_SCROLL_OFFSET = 24;
const PILLS_SCROLL_OFFSET = 56;
const BOTTOM_FALLBACK_PX = 24;

function compareDomOrder(a: TocChapter, b: TocChapter): number {
  if (a.element === b.element) return 0;
  const pos = a.element.compareDocumentPosition(b.element);
  if (pos & Node.DOCUMENT_POSITION_FOLLOWING) return -1;
  if (pos & Node.DOCUMENT_POSITION_PRECEDING) return 1;
  return 0;
}

function sameChapterList(a: readonly TocChapter[], b: readonly TocChapter[]): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i].id !== b[i].id || a[i].title !== b[i].title || a[i].element !== b[i].element) {
      return false;
    }
  }
  return true;
}

function readHostWidth(host: HTMLElement): number {
  if (host.clientWidth > 0) return host.clientWidth;
  return host.getBoundingClientRect?.().width ?? 0;
}

/** Pure scroll-spy resolution: picks the last chapter at or above the reading threshold, with a bottom-of-page fallback. */
export function computeActiveChapter(
  scroller: HTMLElement,
  chapters: readonly TocChapter[],
  mode: TocMode,
): string | null {
  if (chapters.length === 0) return null;
  if (scroller.scrollTop <= 0) return chapters[0].id;
  const scrollable = scroller.scrollHeight > scroller.clientHeight + 1;
  if (
    scrollable &&
    scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - BOTTOM_FALLBACK_PX
  ) {
    return chapters[chapters.length - 1].id;
  }
  const scrollerTop = scroller.getBoundingClientRect().top;
  const threshold = scrollerTop + (mode === "pills" ? PILLS_THRESHOLD_OFFSET : RAIL_THRESHOLD_OFFSET);
  let active = chapters[0].id;
  for (const chapter of chapters) {
    const top = chapter.element.getBoundingClientRect().top;
    if (top <= threshold) {
      active = chapter.id;
    } else {
      break;
    }
  }
  return active;
}

export interface SettingsTocProviderProps {
  scrollerRef: RefObject<HTMLElement | null>;
  /** Active search/hash anchor from Settings so scroll-spy releases any click lock and syncs cleanly. */
  activeAnchor?: string | null;
  children: ReactNode;
}

export function SettingsTocProvider({ scrollerRef, activeAnchor, children }: SettingsTocProviderProps) {
  const registryRef = useRef<Map<string, TocChapter>>(new Map());
  const [chapters, setChapters] = useState<readonly TocChapter[]>([]);
  const [hostWidth, setHostWidth] = useState<number>(0);
  const [activeId, setActiveId] = useState<string | null>(null);
  const lockUntilRef = useRef<number>(0);
  const lockTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  const syncChapters = useCallback(() => {
    const next = [...registryRef.current.values()].sort(compareDomOrder);
    setChapters((prev) => (sameChapterList(prev, next) ? prev : next));
  }, []);

  const register = useCallback((entry: TocChapter) => {
    registryRef.current.set(entry.id, entry);
    syncChapters();
    return () => {
      const current = registryRef.current.get(entry.id);
      if (current?.element === entry.element) {
        registryRef.current.delete(entry.id);
        syncChapters();
      }
    };
  }, [syncChapters]);

  // Synchronously read width before paint when scroller is already mounted (e.g. switching Settings tabs).
  useLayoutEffect(() => {
    const host = scrollerRef.current;
    if (!host) return;
    const width = readHostWidth(host);
    setHostWidth((prev) => (prev === width ? prev : width));
  }, [scrollerRef]);

  // Attach ResizeObserver after commit so initial mount (where parent ref attaches after child layout effects)
  // always measures the scroller and adapts dynamically to sidebar/panel resizing.
  useEffect(() => {
    const host = scrollerRef.current;
    if (!host) return;
    const updateWidth = (measured?: number) => {
      const width = measured && measured > 0 ? measured : readHostWidth(host);
      setHostWidth((prev) => (prev === width ? prev : width));
    };
    updateWidth();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver((entries) => {
      const width = entries[0]?.contentRect?.width;
      updateWidth(width);
    });
    observer.observe(host);
    return () => observer.disconnect();
  }, [scrollerRef]);

  const mode: TocMode =
    chapters.length < TOC_MIN_CHAPTERS
      ? "none"
      : hostWidth >= TOC_WIDE_MIN_WIDTH
        ? "rail"
        : "pills";

  const updateActiveFromScroll = useCallback(() => {
    const scroller = scrollerRef.current;
    if (!scroller || chapters.length === 0) {
      setActiveId((prev) => (prev === null ? prev : null));
      return;
    }
    if (Date.now() < lockUntilRef.current) return;
    const next = computeActiveChapter(scroller, chapters, mode);
    setActiveId((prev) => (prev === next ? prev : next));
  }, [chapters, mode, scrollerRef]);

  // Release click lock whenever Settings search or a #hash jump takes over scrolling.
  useEffect(() => {
    if (!activeAnchor) return;
    lockUntilRef.current = 0;
    clearTimeout(lockTimerRef.current);
    const rafId = requestAnimationFrame(() => updateActiveFromScroll());
    return () => cancelAnimationFrame(rafId);
  }, [activeAnchor, updateActiveFromScroll]);

  // Keep native scrollIntoView jumps (search results, #hash anchors) clear of the sticky pill bar.
  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller) return;
    scroller.style.scrollPaddingTop = mode === "pills" ? `${PILLS_SCROLL_OFFSET}px` : "";
    return () => {
      scroller.style.scrollPaddingTop = "";
    };
  }, [mode, scrollerRef]);

  useEffect(() => {
    if (chapters.length === 0) {
      setActiveId(null);
      return;
    }
    setActiveId((prev) => {
      if (prev && chapters.some((c) => c.id === prev)) return prev;
      const scroller = scrollerRef.current;
      return scroller ? computeActiveChapter(scroller, chapters, mode) : chapters[0].id;
    });
  }, [chapters, mode, scrollerRef]);

  useEffect(() => {
    const scroller = scrollerRef.current;
    if (!scroller || chapters.length < TOC_MIN_CHAPTERS) return;
    let rafId = 0;
    let scheduled = false;
    const onScroll = () => {
      if (scheduled) return;
      scheduled = true;
      rafId = requestAnimationFrame(() => {
        scheduled = false;
        rafId = 0;
        updateActiveFromScroll();
      });
    };
    scroller.addEventListener("scroll", onScroll, { passive: true });
    return () => {
      scroller.removeEventListener("scroll", onScroll);
      if (scheduled && rafId) cancelAnimationFrame(rafId);
    };
  }, [chapters.length, scrollerRef, updateActiveFromScroll]);

  useEffect(() => () => clearTimeout(lockTimerRef.current), []);

  const scrollTo = useCallback((id: string) => {
    const target = registryRef.current.get(id);
    if (!target) return;
    setActiveId(id);
    lockUntilRef.current = Date.now() + CLICK_LOCK_MS;
    clearTimeout(lockTimerRef.current);
    lockTimerRef.current = setTimeout(() => {
      lockUntilRef.current = 0;
    }, CLICK_LOCK_MS);

    const scroller = scrollerRef.current;
    const behavior = scrollBehavior();
    if (scroller && typeof scroller.scrollTo === "function") {
      const offset = mode === "pills" ? PILLS_SCROLL_OFFSET : RAIL_SCROLL_OFFSET;
      const top = Math.max(
        0,
        scroller.scrollTop + (target.element.getBoundingClientRect().top - scroller.getBoundingClientRect().top) - offset,
      );
      scroller.scrollTo({ top, behavior });
    } else {
      target.element.scrollIntoView?.({ block: "start", behavior });
    }
  }, [mode, scrollerRef]);

  const value = useMemo<TocContextValue>(
    () => ({ mode, chapters, activeId, register, scrollTo }),
    [mode, chapters, activeId, register, scrollTo],
  );

  return <SettingsTocContext.Provider value={value}>{children}</SettingsTocContext.Provider>;
}

export interface SettingsTocLayoutProps {
  scrollerRef: RefObject<HTMLElement | null>;
  activeAnchor?: string | null;
  contentStyle?: React.CSSProperties;
  children: ReactNode;
}

export function SettingsTocLayout({ scrollerRef, activeAnchor, contentStyle, children }: SettingsTocLayoutProps) {
  return (
    <SettingsTocProvider scrollerRef={scrollerRef} activeAnchor={activeAnchor}>
      <SettingsTocShell contentStyle={contentStyle}>{children}</SettingsTocShell>
    </SettingsTocProvider>
  );
}

function scrollPillIntoStrip(strip: HTMLElement, pill: HTMLElement) {
  const stripRect = strip.getBoundingClientRect();
  const pillRect = pill.getBoundingClientRect();
  if (stripRect.width <= 0 || pillRect.width <= 0) return;

  let delta = 0;
  if (pillRect.left < stripRect.left - 0.5) {
    delta = pillRect.left - stripRect.left;
  } else if (pillRect.right > stripRect.right + 0.5) {
    delta = pillRect.right - stripRect.right;
  } else {
    return;
  }

  const left = Math.max(0, strip.scrollLeft + delta);
  if (Math.abs(left - strip.scrollLeft) < 0.5) return;

  if (typeof strip.scrollTo === "function") {
    strip.scrollTo({ left, behavior: scrollBehavior() });
  } else {
    strip.scrollLeft = left;
  }
}

function SettingsTocShell({ contentStyle, children }: { contentStyle?: React.CSSProperties; children: ReactNode }) {
  const { mode, chapters, activeId, scrollTo } = useContext(SettingsTocContext);
  const pillsStripRef = useRef<HTMLDivElement>(null);
  const pillsRow = useSidewaysRow({ ref: pillsStripRef });
  const pillRefs = useRef<Map<string, HTMLButtonElement>>(new Map());

  // Keep the active pill visible within the horizontal strip without calling scrollIntoView,
  // which would also scroll the outer vertical scroller against its scroll-padding-top.
  useEffect(() => {
    if (mode !== "pills" || !activeId) return;
    const strip = pillsStripRef.current;
    const pill = pillRefs.current.get(activeId);
    if (!strip || !pill) return;
    scrollPillIntoStrip(strip, pill);
  }, [mode, activeId]);

  const tocLabel = t("settings-toc.on_this_page");

  return (
    <div className="min-w-0" data-settings-toc-mode={mode}>
      {mode === "pills" && (
        <nav
          data-settings-toc="pills"
          aria-label={tocLabel}
          className="sticky top-0 z-10 border-b border-line/60 bg-canvas/90 px-5 py-2 backdrop-blur-sm sm:px-8"
        >
          <div
            ref={pillsRow}
            className="mx-auto flex max-w-[760px] items-center gap-1.5 overflow-x-auto scrollbar-none"
          >
            {chapters.map((chapter) => {
              const active = chapter.id === activeId;
              return (
                <button
                  key={chapter.id}
                  ref={(el) => {
                    if (el) pillRefs.current.set(chapter.id, el);
                    else pillRefs.current.delete(chapter.id);
                  }}
                  type="button"
                  onClick={() => scrollTo(chapter.id)}
                  aria-current={active ? "location" : undefined}
                  className={cx(
                    "shrink-0 whitespace-nowrap rounded-full px-3 py-1 text-label transition-colors pointer-coarse:min-h-9",
                    "focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-accent",
                    active
                      ? "bg-surface font-medium text-ink shadow-hairline"
                      : "text-ink-3 hover:bg-hover hover:text-ink-2",
                  )}
                >
                  {chapter.title}
                </button>
              );
            })}
          </div>
        </nav>
      )}
      <div
        className={cx(
          "mx-auto px-5 py-6 sm:px-8",
          mode === "rail"
            ? "flex max-w-[1040px] items-start justify-center gap-8 xl:gap-10"
            : "max-w-[760px]",
        )}
      >
        {/* Keep children at an invariant tree slot so wide/narrow mode flips never unmount forms. */}
        <div
          className={cx("min-w-0", mode === "rail" ? "w-full max-w-[760px]" : "w-full")}
          style={contentStyle}
        >
          {children}
        </div>
        {mode === "rail" && (
          <nav
            data-settings-toc="rail"
            aria-label={tocLabel}
            className="sticky top-6 w-[176px] shrink-0 self-start"
          >
            <div className="mb-2 text-submeta font-medium text-ink-3">{tocLabel}</div>
            <ul className="border-l border-line">
              {chapters.map((chapter) => {
                const active = chapter.id === activeId;
                return (
                  <li key={chapter.id}>
                    <button
                      type="button"
                      onClick={() => scrollTo(chapter.id)}
                      aria-current={active ? "location" : undefined}
                      className={cx(
                        "-ml-px block w-full border-l-[1.5px] py-1 pl-3 text-left text-label leading-snug transition-colors",
                        "focus-visible:rounded-r-chip focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-accent",
                        active
                          ? "border-accent font-medium text-ink"
                          : "border-transparent text-ink-3 hover:border-line-strong hover:text-ink-2",
                      )}
                    >
                      {chapter.title}
                    </button>
                  </li>
                );
              })}
            </ul>
          </nav>
        )}
      </div>
    </div>
  );
}

export interface SettingsChapterProps {
  id: string;
  title: string;
  children: ReactNode;
  className?: string;
  /** Render the chapter's visible heading; set false when the child already renders its own primary heading. */
  showHeading?: boolean;
}

export function SettingsChapter({
  id,
  title,
  children,
  className,
  showHeading = true,
}: SettingsChapterProps) {
  const { mode, register } = useContext(SettingsTocContext);
  const sectionRef = useRef<HTMLElement>(null);

  useLayoutEffect(() => {
    const element = sectionRef.current;
    if (!element) return;
    return register({ id, title, element });
  }, [id, title, register]);

  return (
    <section
      ref={sectionRef}
      id={`chapter-${id}`}
      data-settings-chapter={id}
      className={cx(
        mode === "pills" ? "scroll-mt-14" : "scroll-mt-6",
        showHeading && "mt-8 first:mt-0",
        className,
      )}
    >
      {showHeading && (
        <h2 className="mb-3 px-1 text-meta font-semibold tracking-[-0.01em] text-ink-2">
          {title}
        </h2>
      )}
      {children}
    </section>
  );
}
