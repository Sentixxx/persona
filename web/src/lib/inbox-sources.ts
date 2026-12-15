// Whether anything feeds the inbox yet (docs/assistant/onboarding.md 4.5 "Rewriting the empty states"): an empty inbox with no source connected says
// "No message sources yet" and lists the sources a few taps connect, not "All caught up". A source is connected when the hub has a mail
// account, Feishu set up (feature lark), or a connector that brings items in and is signed in.
import { useEffect, useState, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { api, credentialOwner, subscribeCredentialOwner } from "./api";
import { isEnabled, isSignedIn, listConnectors, otherConnectors, signsInHere, storesData, type HubConnector } from "./connectors";
import { loadMailAccounts, useMailboxEnabled } from "./mail";
import { ownedSub, stampedHeaders } from "./manager-choice";
import { larkOn, onHubEvent, useStore } from "./store";
import type { InboxSourceChoice } from "./inbox-sources-wire";
import type { InboxFilter, InboxItem } from "./inbox";

export function inboxSourceKey(source: string, label = ""): string {
  return `source:${JSON.stringify([source, label])}`;
}

export function inboxSourceView(items: InboxItem[], filter: InboxFilter) {
  const key = filter.source;
  if (!key.startsWith("source:[")) return { items, filter };
  const rows = items.filter((item) => key === inboxSourceKey(item.source) || key === inboxSourceKey(item.source, item.source_label));
  return { items: rows, filter: { ...filter, source: "" } };
}

const noSourceOptions: InboxSourceChoice[] = [];

export function useInboxSourceOptions(manager: string): InboxSourceChoice[] {
  const offered = useStore((state) => state.features.includes("inbox_source_labels"));
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [answer, setAnswer] = useState<{ manager: string; owner: string; options: InboxSourceChoice[] }>();
  useEffect(() => {
    setAnswer(undefined);
    if (!offered) return;
    let request = 0;
    const load = async () => {
      const seq = ++request;
      try {
        const result = await api<{ source_options?: InboxSourceChoice[] }>("/inbox/sources?sources=all", { headers: stampedHeaders(manager) });
        if (seq === request && owner === credentialOwner()) setAnswer({ manager, owner, options: result.source_options ?? noSourceOptions });
      } catch {
        if (seq === request) setAnswer(undefined);
      }
    };
    void load();
    const off = onHubEvent("inbox", () => void load());
    return () => { request++; off(); };
  }, [offered, manager, owner]);
  return offered && answer?.manager === manager && answer.owner === owner ? answer.options : noSourceOptions;
}

/** A source to connect from the empty inbox, and the settings page that does it. */
export interface SourceOffer {
  id: string;
  name: string;
  href: string;
}

export interface SourcesInput {
  /** Mail accounts, or undefined when live mail is unavailable. */
  mail?: number;
  /** Feishu: undefined on a hub without it (feature lark), else whether it is set up. */
  lark?: boolean;
  connectors: HubConnector[];
}

const MAX_CONNECTOR_OFFERS = 3;

const connectorsHref = (id?: string, manager?: string) => `/settings?tab=connectors${id ? `&connector=${encodeURIComponent(ownedSub(id, manager))}` : ""}`;

/** A connector that brings items in and is switched on and signed in feeds the inbox (its `inbox` switch, when it has one). */
function feeds(c: HubConnector): boolean {
  return isEnabled(c) && isSignedIn(c) && storesData(c) && c.inbox !== false;
}

/** Whether a source is connected, and the few-tap ones to offer: "Mail" first, Lark where the hub has it, then the
 *  connectors that sign in here (a QR code, a device code) and bring items in. */
export function inboxSources(input: SourcesInput): { connected: boolean; offers: SourceOffer[] } {
  const others = otherConnectors(input.connectors, input.lark !== undefined);
  const connected = (input.mail ?? 0) > 0 || input.lark === true || others.some(feeds);
  const offers: SourceOffer[] = input.mail === undefined ? [] : [{ id: "mail", name: t("lib-inbox-sources.mail"), href: connectorsHref() }];
  if (input.lark === false) offers.push({ id: "lark", name: t("lib-inbox-sources.lark"), href: connectorsHref() });
  const signIns = others.filter((c) => signsInHere(c) && storesData(c) && !isSignedIn(c)).slice(0, MAX_CONNECTOR_OFFERS);
  for (const c of signIns) offers.push({ id: c.id, name: c.name, href: connectorsHref(c.id, c.manager) });
  return { connected, offers };
}

/** The sources, read once `on` (an empty inbox); null while unknown or when the hub could not say (the inbox then
 *  keeps its plain "All caught up"). */
export function useInboxSources(on: boolean): { connected: boolean; offers: SourceOffer[] } | null {
  const lark = useStore(larkOn);
  const mailOn = useMailboxEnabled();
  const hasConnectors = useStore((s) => s.features.includes("connectors"));
  const [sources, setSources] = useState<{ connected: boolean; offers: SourceOffer[] } | null>(null);
  useEffect(() => {
    if (!on) return;
    let live = true;
    Promise.all([
      mailOn ? loadMailAccounts() : Promise.resolve(undefined),
      lark ? api<{ configured?: boolean }>("/lark/status").then((s) => !!s.configured) : Promise.resolve(undefined),
      hasConnectors ? listConnectors() : Promise.resolve([] as HubConnector[]),
    ])
      .then(([mail, larkSet, connectors]) => live && setSources(inboxSources({ mail: mail?.length, lark: larkSet, connectors })))
      .catch(() => live && setSources(null));
    return () => {
      live = false;
    };
  }, [on, lark, mailOn, hasConnectors]);
  return on ? sources : null;
}
