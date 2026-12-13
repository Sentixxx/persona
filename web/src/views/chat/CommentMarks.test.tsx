// @vitest-environment jsdom
import { act, StrictMode, useRef, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { anchorOf, jumpToComment } from "../../lib/comment-marks";
import { textQuote } from "../../lib/comments";
import { addQuote, getQuotes, removeQuote, setQuotes, storedQuotes } from "../../lib/drafts";
import { ChatActionsContext, type ChatActions } from "./chat-actions";
import { preloadCommentBar } from "./CommentBarOverlay";
import { CommentMarks } from "./CommentMarks";
import { landCommentPassage } from "./land-message";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeHighlight {
  ranges: AbstractRange[];
  constructor(...ranges: AbstractRange[]) {
    this.ranges = ranges;
  }
}

let highlightsMap: Map<string, FakeHighlight>;
let origCSSDesc: PropertyDescriptor | undefined;
let origHighlightDesc: PropertyDescriptor | undefined;
let origResizeObserverDesc: PropertyDescriptor | undefined;
let origGetClientRects: typeof Range.prototype.getClientRects;
let origScrollTo: typeof Element.prototype.scrollTo;
let resizeObserverCount = 0;

function restoreGlobalProp(name: string, desc: PropertyDescriptor | undefined) {
  if (desc) Object.defineProperty(globalThis, name, desc);
  else Reflect.deleteProperty(globalThis, name);
}

function makeActions(draftKey: string): ChatActions {
  return {
    draftKey,
    title: `Chat ${draftKey}`,
    canCompose: true,
    speaker: "Assistant",
    images: () => [],
  };
}

function makeAnchor(itemId: string, fullText: string, target: string, version?: string) {
  const host = document.createElement("div");
  host.setAttribute("data-items", itemId);
  if (version && version !== "original") host.dataset.replyTranslation = version;
  const p = document.createElement("p");
  p.textContent = fullText;
  host.append(p);
  const start = fullText.indexOf(target);
  if (start < 0) throw new Error(`missing target ${target}`);
  const range = document.createRange();
  range.setStart(p.firstChild!, start);
  range.setEnd(p.firstChild!, start + target.length);
  return anchorOf(range)!;
}

function ChatPane({
  draftKey,
  itemId,
  text,
  quoted,
  version,
  hidden,
  jump,
  visitMessage,
  lightMessage,
}: {
  draftKey: string;
  itemId: string;
  text: string;
  quoted?: boolean;
  version?: string;
  hidden?: boolean;
  jump?: (words: Range, topOffset: number) => void;
  visitMessage?: ComponentProps<typeof CommentMarks>["visitMessage"];
  lightMessage?: (message: HTMLElement) => void;
}) {
  const scroller = useRef<HTMLDivElement | null>(null);
  const visit: NonNullable<typeof visitMessage> = (anchor, flash) => {
    if (!anchor) return;
    const el = scroller.current!;
    const message = el.querySelector<HTMLElement>(`[data-items="${anchor.item}"]`);
    if (message) landCommentPassage(message, el, anchor, (row, offset) => {
      if (row instanceof Range) jump?.(row, offset);
    }, lightMessage ?? (() => {}), flash);
  };
  return (
    <ChatActionsContext.Provider value={makeActions(draftKey)}>
      <div ref={scroller} style={{ position: "relative" }}>
        <div>
          {hidden ? <div data-segment-placeholder /> : <div data-items={itemId} data-reply-translation={version === "original" ? undefined : version}>
            {quoted ? <blockquote><p>{text}</p></blockquote> : <p>{text}</p>}
          </div>}
        </div>
        <CommentMarks scroller={scroller} jump={jump} visitMessage={visitMessage ?? visit} />
      </div>
    </ChatActionsContext.Provider>
  );
}

function highlightTexts(name: string): string[] {
  const h = highlightsMap.get(name);
  if (!h) return [];
  return h.ranges.map((r) => (r as Range).toString());
}

const usedKeys: string[] = [];
const mounted: { root: Root; host: HTMLDivElement }[] = [];

function mountPane(node: React.ReactNode): { root: Root; host: HTMLDivElement } {
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  act(() => {
    root.render(node);
  });
  const entry = { root, host };
  mounted.push(entry);
  return entry;
}

function unmountPane(entry: { root: Root; host: HTMLDivElement }) {
  act(() => {
    entry.root.unmount();
  });
  entry.host.remove();
  const idx = mounted.indexOf(entry);
  if (idx >= 0) mounted.splice(idx, 1);
}

function seedComment(draftKey: string, itemId: string, fullText: string, target: string): string {
  usedKeys.push(draftKey);
  const anchor = makeAnchor(itemId, fullText, target);
  let id = "";
  act(() => {
    id = addQuote(draftKey, textQuote(target, anchor), false);
  });
  return id;
}

beforeEach(() => {
  highlightsMap = new Map();
  resizeObserverCount = 0;

  origCSSDesc = Object.getOwnPropertyDescriptor(globalThis, "CSS");
  origHighlightDesc = Object.getOwnPropertyDescriptor(globalThis, "Highlight");
  origResizeObserverDesc = Object.getOwnPropertyDescriptor(globalThis, "ResizeObserver");
  origGetClientRects = Range.prototype.getClientRects;
  origScrollTo = Element.prototype.scrollTo;

  Object.defineProperty(globalThis, "CSS", {
    configurable: true,
    writable: true,
    value: { highlights: highlightsMap },
  });
  Object.defineProperty(globalThis, "Highlight", {
    configurable: true,
    writable: true,
    value: FakeHighlight,
  });

  Object.defineProperty(globalThis, "ResizeObserver", {
    configurable: true,
    writable: true,
    value: class FakeResizeObserver {
      constructor() {
        resizeObserverCount++;
      }
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  });

  Range.prototype.getClientRects = function fakeRects() {
    const rect = { left: 10, top: 20, right: 60, bottom: 36, width: 50, height: 16, x: 10, y: 20, toJSON: () => ({}) } as DOMRect;
    return [rect] as unknown as DOMRectList;
  };
  Element.prototype.scrollTo = vi.fn();
});

afterEach(() => {
  while (mounted.length) {
    const entry = mounted.pop()!;
    act(() => {
      entry.root.unmount();
    });
    entry.host.remove();
  }
  while (usedKeys.length) {
    setQuotes(usedKeys.pop()!, []);
  }
  vi.useRealTimers();

  restoreGlobalProp("CSS", origCSSDesc);
  restoreGlobalProp("Highlight", origHighlightDesc);
  restoreGlobalProp("ResizeObserver", origResizeObserverDesc);
  Range.prototype.getClientRects = origGetClientRects;
  Element.prototype.scrollTo = origScrollTo;
  document.body.innerHTML = "";
});

describe("highlighting a quote while writing a comment", () => {
  afterEach(() => {
    document.getSelection()?.removeAllRanges();
    vi.unstubAllGlobals();
  });

  it.each([
    { mode: "native", action: "save" },
    { mode: "native", action: "cancel" },
    { mode: "fallback", action: "save" },
    { mode: "fallback", action: "cancel" },
  ])("keeps the passage visible until $action with $mode highlighting", async ({ mode, action }) => {
    await preloadCommentBar();
    if (mode === "fallback") Reflect.deleteProperty(globalThis, "Highlight");
    vi.stubGlobal("matchMedia", (query: string) => ({
      matches: query === "(any-pointer: fine)", media: query, addEventListener() {}, removeEventListener() {},
    }));
    const draftKey = `test-quote-${mode}-${action}`;
    usedKeys.push(draftKey);
    const { host } = mountPane(<ChatPane draftKey={draftKey} itemId="reply#0" text="Read this exact passage." quoted />);
    host.firstElementChild!.getBoundingClientRect = () => new DOMRect(0, 0, 600, 500);
    const node = host.querySelector("blockquote p")!.firstChild!;
    const range = document.createRange();
    range.setStart(node, 5);
    range.setEnd(node, 15);
    await act(async () => {
      const selection = document.getSelection()!;
      selection.removeAllRanges();
      selection.addRange(range);
      document.dispatchEvent(new Event("selectionchange"));
      await new Promise(requestAnimationFrame);
    });
    if (mode === "native") {
      expect(document.getSelection()!.toString()).toBe("this exact");
      expect(highlightTexts("persona-comment-draft")).toEqual(["this exact"]);
      expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    }
    const field = document.querySelector<HTMLTextAreaElement>("[data-comment-bar] textarea")!;
    act(() => field.focus());
    await act(async () => {
      document.getSelection()!.removeAllRanges();
      document.dispatchEvent(new Event("selectionchange"));
      const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      setValue.call(field, "Remember this");
      field.dispatchEvent(new Event("input", { bubbles: true }));
      await new Promise(requestAnimationFrame);
    });
    const draftRect = () => host.querySelector("[data-comment-draft] [data-comment-rect]");
    expect(document.activeElement).toBe(field);
    expect(document.getSelection()!.isCollapsed).toBe(true);
    expect(host.querySelector("[data-comment-pin]")).toBeNull();
    if (mode === "native") {
      expect(highlightTexts("persona-comment-draft")).toEqual(["this exact"]);
      expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    } else expect(draftRect()?.getAttribute("style")).toContain("border-bottom");

    await act(async () => {
      if (action === "save") document.querySelector<HTMLButtonElement>("[data-comment-save]")!.click();
      else field.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(document.querySelector("[data-comment-bar]")).toBeNull();
    expect(highlightTexts("persona-comment-draft")).toEqual([]);
    expect(highlightTexts("persona-comment-flash")).toEqual([]);
    expect(draftRect()).toBeNull();
    if (action === "save") {
      expect(getQuotes(draftKey).list[0]).toMatchObject({ text: "this exact", comment: { body: "Remember this" } });
      expect(host.querySelector('[data-comment-pin="1"]')).not.toBeNull();
      if (mode === "native") expect(highlightTexts("persona-comment")).toEqual(["this exact"]);
      else expect(host.querySelector("[data-comment-mark] [data-comment-rect]")).not.toBeNull();
    } else {
      expect(getQuotes(draftKey).list).toEqual([]);
      expect(host.querySelector("[data-comment-marks]")).toBeNull();
    }
  });

  it("clears only selections that overlap a flashed passage", () => {
    const text = "Read this exact passage.";
    const draftKey = "test-flash-overlap";
    const { host } = mountPane(<ChatPane draftKey={draftKey} itemId="reply" text={text} />);
    const id = seedComment(draftKey, "reply", text, "this exact");
    const node = host.querySelector("p")!.firstChild!;
    const pick = (from: number, to: number) => {
      const range = document.createRange();
      range.setStart(node, from);
      range.setEnd(node, to);
      document.getSelection()!.removeAllRanges();
      document.getSelection()!.addRange(range);
    };
    pick(16, 23);
    act(() => { expect(jumpToComment(id)).toBe(true); });
    expect(document.getSelection()!.toString()).toBe("passage");
    pick(10, 23);
    act(() => { expect(jumpToComment(id)).toBe(true); });
    expect(document.getSelection()!.isCollapsed).toBe(true);
    expect(highlightTexts("persona-comment-flash")).toEqual(["this exact"]);
  });
});

describe("CommentMarks multi-instance CSS.highlights coordination", () => {
  it("preserves main chat draft highlights when an empty side chat opens and closes", () => {
    const mainKey = "test-main-open-close";
    const sideKey = "test-side-empty";

    mountPane(<ChatPane draftKey={mainKey} itemId="m-main" text="Use the cache first." />);
    seedComment(mainKey, "m-main", "Use the cache first.", "cache");
    expect(highlightTexts("persona-comment")).toEqual(["cache"]);

    // Opening a SidePanel chat with no draft comments must not wipe main chat highlights.
    const side = mountPane(<ChatPane draftKey={sideKey} itemId="m-side" text="Side chat output." />);
    expect(highlightTexts("persona-comment")).toEqual(["cache"]);

    // Closing the SidePanel chat must also leave main chat highlights intact.
    unmountPane(side);
    expect(highlightTexts("persona-comment")).toEqual(["cache"]);
  });

  it("merges simultaneous highlights across two chats, isolates flash, and cleans up only the closed chat", () => {
    vi.useFakeTimers();
    const mainKey = "test-main-both";
    const sideKey = "test-side-both";

    const main = mountPane(<ChatPane draftKey={mainKey} itemId="m1" text="Check alpha behavior." />);
    const side = mountPane(<ChatPane draftKey={sideKey} itemId="s1" text="Check beta behavior." />);
    const mainId = seedComment(mainKey, "m1", "Check alpha behavior.", "alpha");
    seedComment(sideKey, "s1", "Check beta behavior.", "beta");

    expect(highlightTexts("persona-comment")).toEqual(["alpha", "beta"]);
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);

    // Jumping to main's comment flashes only alpha while keeping beta in the base highlight.
    act(() => {
      expect(jumpToComment(mainId)).toBe(true);
    });
    expect(highlightTexts("persona-comment-flash")).toEqual(["alpha"]);
    expect(highlightTexts("persona-comment")).toEqual(["beta"]);

    // Unmounting side removes only beta; alpha remains flashed and then returns to base.
    unmountPane(side);
    expect(highlightTexts("persona-comment-flash")).toEqual(["alpha"]);
    expect(highlightsMap.has("persona-comment")).toBe(false);

    act(() => {
      vi.advanceTimersByTime(1400);
    });
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    expect(highlightTexts("persona-comment")).toEqual(["alpha"]);

    // Unmounting the last chat deletes the global highlight entries completely.
    unmountPane(main);
    expect(highlightsMap.has("persona-comment")).toBe(false);
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
  });

  it("clearing draft comments in one chat leaves another chat's highlights untouched", () => {
    const mainKey = "test-main-clear";
    const sideKey = "test-side-clear";

    mountPane(<ChatPane draftKey={mainKey} itemId="m1" text="Keep primary token." />);
    mountPane(<ChatPane draftKey={sideKey} itemId="s1" text="Clear secondary token." />);
    seedComment(mainKey, "m1", "Keep primary token.", "primary");
    seedComment(sideKey, "s1", "Clear secondary token.", "secondary");
    expect(highlightTexts("persona-comment")).toEqual(["primary", "secondary"]);

    act(() => {
      setQuotes(sideKey, []);
    });
    expect(highlightTexts("persona-comment")).toEqual(["primary"]);
  });

  it("resets the flash timer on repeated jumps and does not recreate ResizeObserver while flashing", () => {
    vi.useFakeTimers();
    const mainKey = "test-flash-timer";

    mountPane(<ChatPane draftKey={mainKey} itemId="m1" text="Pulse repeated target." />);
    const id = seedComment(mainKey, "m1", "Pulse repeated target.", "repeated");
    const observersAfterMount = resizeObserverCount;
    expect(observersAfterMount).toBe(1);

    act(() => {
      expect(jumpToComment(id)).toBe(true);
    });
    expect(highlightTexts("persona-comment-flash")).toEqual(["repeated"]);
    expect(resizeObserverCount).toBe(observersAfterMount);

    // Jumping again at 1000ms must cancel the first 1400ms timeout so flash stays active at 1500ms.
    act(() => {
      vi.advanceTimersByTime(1000);
      expect(jumpToComment(id)).toBe(true);
    });
    act(() => {
      vi.advanceTimersByTime(500);
    });
    expect(highlightTexts("persona-comment-flash")).toEqual(["repeated"]);

    // Full 1400ms after the second jump clears the flash without recreating observers.
    act(() => {
      vi.advanceTimersByTime(900);
    });
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    expect(highlightTexts("persona-comment")).toEqual(["repeated"]);
    expect(resizeObserverCount).toBe(observersAfterMount);
  });

  it("highlights pre-existing persisted draft comments on initial mount inside the scroller", () => {
    const key = "test-persisted-on-mount";
    seedComment(key, "m1", "Persisted draft highlight.", "Persisted");

    const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Persisted draft highlight." />);
    expect(highlightTexts("persona-comment")).toEqual(["Persisted"]);
    expect(resizeObserverCount).toBe(1);

    unmountPane(entry);
    expect(highlightsMap.has("persona-comment")).toBe(false);
  });

  it.each([
    ["original", "zh-Hans", "Full report is ready.", "完整报告已就绪。", "report"],
    ["zh-Hans", "original", "完整报告已就绪。", "Full report is ready.", "报告"],
  ])("keeps the %s quote when %s is shown and lands on the whole reply", (version, next, source, shown, quote) => {
    const key = `test-comment-version-${version}`;
    usedKeys.push(key);
    const jump = vi.fn();
    const lightMessage = vi.fn();
    const pane = (text: string, version: string) => <ChatPane draftKey={key} itemId="m1" text={text} version={version} jump={jump} lightMessage={lightMessage} />;
    const entry = mountPane(pane(source, version));
    let id!: string;
    act(() => { id = addQuote(key, textQuote(quote, makeAnchor("m1", source, quote, version)), false); });
    expect(storedQuotes(key)[0]).toMatchObject({ text: quote, comment: { anchor: { item: "m1", version } } });

    act(() => entry.root.render(pane(shown, next)));
    act(() => { expect(jumpToComment(id)).toBe(true); });
    expect(lightMessage).toHaveBeenCalledWith(entry.host.querySelector('[data-items="m1"]'));
    expect(jump).not.toHaveBeenCalled();
    expect(storedQuotes(key)[0].text).toBe(quote);

    act(() => entry.root.render(pane(source, version)));
    act(() => { expect(jumpToComment(id)).toBe(true); });
    expect(jump.mock.calls[0][0].toString()).toBe(quote);
    expect(highlightTexts("persona-comment-flash")).toEqual([quote]);
  });

  it("requests an unmounted reply by id before looking up and flashing its passage", () => {
    const key = "test-deferred-comment";
    const text = "Bring back the earlier words.";
    const id = seedComment(key, "m1", text, "earlier words");
    const jump = vi.fn();
    const visit = vi.fn<NonNullable<ComponentProps<typeof CommentMarks>["visitMessage"]>>();
    const pane = (hidden?: boolean) => <ChatPane draftKey={key} itemId="m1" text={text} hidden={hidden} jump={jump} visitMessage={visit} />;
    const entry = mountPane(pane(true));
    expect(entry.host.querySelector("[data-items]")).toBeNull();
    act(() => { expect(jumpToComment(id)).toBe(true); });
    expect(jump).not.toHaveBeenCalled();
    expect(visit).toHaveBeenCalledWith(expect.objectContaining({ item: "m1" }), expect.any(Function), expect.any(Function), "earlier words");

    act(() => entry.root.render(pane()));
    const [anchor, flash] = visit.mock.calls[0];
    act(() => landCommentPassage(entry.host.querySelector<HTMLElement>("[data-items]")!, entry.host.firstElementChild as HTMLElement, anchor!, jump, vi.fn(), flash));
    expect(jump.mock.calls[0][0].toString()).toBe("earlier words");
    expect(highlightTexts("persona-comment-flash")).toEqual(["earlier words"]);
  });

  it("clears flash after FLASH_MS even when the jump callback identity changes mid-flash", () => {
    vi.useFakeTimers();
    const key = "test-jump-prop-change";
    const firstJump = vi.fn();
    const secondJump = vi.fn();
    const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Watch flash clear." jump={firstJump} />);
    const id = seedComment(key, "m1", "Watch flash clear.", "flash");

    act(() => {
      expect(jumpToComment(id)).toBe(true);
    });
    expect(firstJump).toHaveBeenCalledTimes(1);
    expect(highlightTexts("persona-comment-flash")).toEqual(["flash"]);

    // Re-rendering with a new jump function mid-flash must not cancel the clear timer.
    act(() => {
      entry.root.render(<ChatPane draftKey={key} itemId="m1" text="Watch flash clear." jump={secondJump} />);
    });
    act(() => {
      vi.advanceTimersByTime(1400);
    });
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    expect(highlightTexts("persona-comment")).toEqual(["flash"]);

    // Subsequent jumps use the latest jump callback.
    act(() => {
      expect(jumpToComment(id)).toBe(true);
    });
    expect(secondJump).toHaveBeenCalledTimes(1);
  });

  it("removes persona-comment-flash immediately when the flashed comment is deleted while another stays", () => {
    vi.useFakeTimers();
    const key = "test-delete-flashed";
    mountPane(<ChatPane draftKey={key} itemId="m1" text="Keep first and drop second." />);
    seedComment(key, "m1", "Keep first and drop second.", "first");
    const secondId = seedComment(key, "m1", "Keep first and drop second.", "second");

    act(() => {
      expect(jumpToComment(secondId)).toBe(true);
    });
    expect(highlightTexts("persona-comment-flash")).toEqual(["second"]);
    expect(highlightTexts("persona-comment")).toEqual(["first"]);

    act(() => {
      removeQuote(key, secondId);
    });
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
    expect(highlightTexts("persona-comment")).toEqual(["first"]);
  });

  it("falls back to overlay rect spans when CSS.highlights is unavailable", () => {
    Reflect.deleteProperty(globalThis, "CSS");
    Reflect.deleteProperty(globalThis, "Highlight");
    const key = "test-fallback-overlay";
    seedComment(key, "m1", "Fallback overlay words.", "overlay");

    const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Fallback overlay words." />);
    const mark = entry.host.querySelector('[data-comment-mark="1"]');
    expect(mark).not.toBeNull();
    expect(mark!.querySelector("[data-comment-rect]")).not.toBeNull();
  });

  it("survives React StrictMode double-mount and cleans up on unmount", () => {
    const key = "test-strict-mode";
    seedComment(key, "m1", "Strict mode highlight.", "highlight");

    const entry = mountPane(
      <StrictMode>
        <ChatPane draftKey={key} itemId="m1" text="Strict mode highlight." />
      </StrictMode>,
    );
    expect(highlightTexts("persona-comment")).toEqual(["highlight"]);

    unmountPane(entry);
    expect(highlightsMap.has("persona-comment")).toBe(false);
    expect(highlightsMap.has("persona-comment-flash")).toBe(false);
  });

  it("tracks scroller bounds only while a comment bar is open and pane-docks an off-screen pin edit", async () => {
    await preloadCommentBar();
    Object.defineProperty(window, "innerWidth", { value: 1280, configurable: true });
    Object.defineProperty(window, "innerHeight", { value: 800, configurable: true });
    window.matchMedia = vi.fn().mockImplementation((query: string) => ({
      matches: query === "(any-pointer: fine)",
      media: query,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }));
    const origRaf = window.requestAnimationFrame;
    window.requestAnimationFrame = (cb: FrameRequestCallback) => {
      cb(0);
      return 1;
    };

    try {
      const key = "test-pane-dock-bounds";
      const entry = mountPane(<ChatPane draftKey={key} itemId="m1" text="Scroll away pin target." />);
      const scroller = entry.host.firstElementChild as HTMLDivElement;
      scroller.getBoundingClientRect = () => new DOMRect(260, 48, 1020, 612);
      seedComment(key, "m1", "Scroll away pin target.", "target");
      expect(resizeObserverCount).toBe(1);

      const pin = entry.host.querySelector<HTMLButtonElement>('[data-comment-pin="1"]')!;
      let pinTop = 180;
      pin.getBoundingClientRect = () => new DOMRect(360, pinTop, 16, 16);

      act(() => pin.click());
      const bar = () => document.querySelector<HTMLElement>("[data-comment-bar]")!;
      expect(bar().dataset.docked).toBeUndefined();
      expect(parseInt(bar().style.left, 10)).toBeGreaterThanOrEqual(268);

      act(() => {
        pinTop = -40;
        scroller.dispatchEvent(new Event("scroll"));
      });
      expect(bar().dataset.docked).toBe("true");
      expect(bar().dataset.dockMode).toBe("pane");
      expect(parseInt(bar().style.left, 10)).toBeGreaterThanOrEqual(260);
      expect(bar().style.bottom).toBe("148px");
      expect(bar().querySelector("[data-comment-jump]")).not.toBeNull();
    } finally {
      window.requestAnimationFrame = origRaf;
    }
  });
});
