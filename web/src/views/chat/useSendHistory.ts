// The composer's send history (issue #2434, after Moshi): ↑ / ↓ walk the messages sent from this conversation when the
// box is empty or still shows one of them, Ctrl+R opens a search over the messages sent from any conversation. A hook
// of its own, so Composer.tsx only forwards a key and tells it what was sent. Desktop only: a touch screen has no
// Ctrl+R, and its arrows do not exist.
import { useCallback, useEffect, useRef, useState, type RefObject } from "react";
import { hasFinePointer } from "../../lib/viewport";
import { canRecall, opensSearch, readHistory, recallStep, recordSent } from "../../lib/send-history";
import { splitSkillDraft } from "../../lib/skill-mentions";
import { editorText, readInlineDraft } from "../../lib/inline-mentions";
import type { InlineMentionInputHandle } from "./InlineMentionInput";

export interface SendHistory {
  /** The search panel is open. */
  searching: boolean;
  /** Offers a key of the text box; true: it was ours and is handled. */
  onKeyDown: (e: React.KeyboardEvent<HTMLElement>) => boolean;
  /** A message went out. */
  record: (text: string) => void;
  /** A row of the search was chosen: it lands in the box (not sent). */
  pick: (text: string) => void;
  closeSearch: () => void;
}

export function useSendHistory(o: {
  draftKey: string;
  draft: string;
  editorText: string;
  setDraft: (text: string) => void;
  setCaret: (at: number) => void;
  input: RefObject<InlineMentionInputHandle | null>;
  disabled?: boolean;
}): SendHistory {
  const { draftKey, draft, setDraft, setCaret, input, disabled } = o;
  const [searching, setSearching] = useState(false);
  // the history message the box shows now, and where it is in the list
  const shown = useRef<{ index: number; text: string } | null>(null);
  useEffect(() => {
    shown.current = null;
    setSearching(false);
  }, [draftKey]);

  const putCaretAtEnd = useCallback(
    (text: string) => {
      const length = editorText(readInlineDraft(splitSkillDraft(text).text)).length;
      setCaret(length);
      requestAnimationFrame(() => {
        input.current?.focus();
        input.current?.setSelectionRange(length, length);
      });
    },
    [input, setCaret],
  );

  const onKeyDown = (e: React.KeyboardEvent<HTMLElement>): boolean => {
    if (disabled || !hasFinePointer()) return false;
    if (opensSearch(e)) {
      e.preventDefault();
      setSearching(true);
      return true;
    }
    if ((e.key !== "ArrowUp" && e.key !== "ArrowDown") || e.shiftKey || e.ctrlKey || e.altKey || e.metaKey) return false;
    const dir = e.key === "ArrowUp" ? "up" : "down";
    if (draft === "") shown.current = null;
    const [start, end] = input.current?.selection() ?? [0, 0];
    if (start !== end) return false;
    const ok = canRecall({
      draft,
      shown: shown.current?.text ?? null,
      dir,
      firstLine: !o.editorText.slice(0, start).includes("\n"),
      lastLine: !o.editorText.slice(end).includes("\n"),
    });
    if (!ok) return false;
    const list = readHistory(draftKey);
    const at = shown.current?.index ?? -1;
    if (list.length === 0 || (at < 0 && dir === "down")) return false;
    const next = recallStep(list.length, at, dir);
    e.preventDefault();
    if (next < 0) {
      shown.current = null;
      setDraft("");
      setCaret(0);
      return true;
    }
    const text = list[next].text;
    shown.current = { index: next, text };
    setDraft(text);
    putCaretAtEnd(text);
    return true;
  };

  return {
    searching,
    onKeyDown,
    record: (text) => {
      shown.current = null;
      recordSent(draftKey, text);
    },
    pick: (text) => {
      shown.current = null;
      setSearching(false);
      setDraft(text);
      putCaretAtEnd(text);
    },
    closeSearch: () => {
      setSearching(false);
      requestAnimationFrame(() => input.current?.focus());
    },
  };
}
