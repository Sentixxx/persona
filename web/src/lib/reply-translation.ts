import { useEffect, useRef, useState } from "react";
import { currentLanguage, t } from "../i18n";
import { credentialOwner, errorText } from "./api";
import { shownManager, useLinkManager } from "./manager-choice";
import type { TranslationState } from "./reply-translation-memory";

export interface ReplyTranslation {
  text?: string;
  shown: boolean;
  pending: boolean;
  error?: string;
  /** The hub's words while its translation model is busy and the reply is asked for once more (translateSelection). */
  notice?: string;
  label: string;
  toggle: () => void;
}

/** A paged reply's stable identity and the loader that returns its complete, not merely visible, words. */
export interface ReplyTranslationSource {
  key: string;
  load: () => Promise<string>;
}

let memory: typeof import("./reply-translation-memory") | undefined;

export function useReplyTranslation(text: string, source?: ReplyTranslationSource, id?: { mid: string; sid: string; item: string; fingerprint?: string }): ReplyTranslation {
  const manager = useLinkManager() ?? shownManager();
  const target = currentLanguage();
  const owner = typeof window === "undefined" ? "" : credentialOwner();
  const key = JSON.stringify([manager, target, id, source ? [source.key] : text]);
  const current = useRef(0);
  const [state, setState] = useState<TranslationState>();
  const value = state?.key === key && state.owner === owner ? state : id && memory?.visible(key, owner);
  const run = (restore: boolean) => {
    const request = ++current.current;
    const active = () => current.current === request && credentialOwner() === owner;
    const update = (next: Partial<TranslationState>) => {
      if (active()) setState({ key, owner, ...next });
    };
    if (!restore && !value?.text) update({ pending: true });
    void import("./reply-translation-memory").then((module) => {
      memory = module;
      if (active()) return module.select({ key, owner, manager, target, source: source?.load ?? text, remember: !!id, restore, value, active, update });
    }).catch((error: unknown) => update({ error: errorText(error) }));
  };
  useEffect(() => {
    if (id && !value) run(true);
    return () => { current.current++; };
  }, [key, owner]);
  return {
    ...value,
    shown: Boolean(value?.shown),
    pending: Boolean(value?.pending),
    label: t(value?.pending ? "chat-messageactions.translating" : value?.shown ? "chat-messageactions.show_original" : "chat-messageactions.translate"),
    toggle: () => { if (!value?.pending) run(false); },
  };
}
