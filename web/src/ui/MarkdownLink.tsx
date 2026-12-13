import { Children, cloneElement, isValidElement, type ComponentProps, type ReactElement, type ReactNode } from "react";
import { t } from "../i18n";
import { conversationTitle } from "../lib/conversations";
import { sessionTitle } from "../lib/format";
import { linkRoute, rootChatURL, type LinkRoute } from "../lib/links";
import { sameManager } from "../lib/manager-choice";
import { useStore, type State } from "../lib/store";
import type { Session } from "../lib/types";
import { Icon, type IconName } from "./icons";
import "./markdown-links.css";

type Anchor = ReactElement<ComponentProps<"a">>;
const glyphs: Partial<Record<LinkRoute["kind"], IconName>> = {
  task: "todo",
  agent: "agent",
  session: "agent",
  conversation: "chat",
  doc: "file",
};
const graphemes = typeof Intl.Segmenter === "function" ? new Intl.Segmenter(undefined, { granularity: "grapheme" }) : undefined;

function prefixGlyph(children: ReactNode, name: IconName) {
  const glyph = <Icon name={name} className="path-link-glyph" />;
  let placed = false;
  function prefix(nodes: ReactNode): ReactNode {
    return Children.map(nodes, (node) => {
      if (placed) return node;
      if (typeof node === "string") {
        const text = node.trimStart();
        if (!text) return node;
        const first = graphemes?.segment(text)[Symbol.iterator]().next().value?.segment ?? String.fromCodePoint(text.codePointAt(0)!);
        const end = node.length - text.length + first.length;
        placed = true;
        return <><span className="path-link-start">{glyph}{node.slice(0, end)}</span>{node.slice(end)}</>;
      }
      if (isValidElement<{ children?: ReactNode }>(node) && node.props.children) {
        return cloneElement(node, undefined, prefix(node.props.children));
      }
      return node;
    });
  }
  const label = prefix(children);
  return placed ? label : <>{glyph}{children}</>;
}

function CachedTodoLink({ link, id, manager }: { link: Anchor; id: string; manager?: string }) {
  const title = useStore((state) => state.todos.find((todo) => todo.id === id && (!manager || sameManager(todo.manager, manager)))?.title?.trim());
  return cloneElement(link, { className: "entity-link", title: title ? id : link.props.title }, prefixGlyph(title || link.props.children, "todo"));
}

type SessionLinkRoute = Extract<LinkRoute, { kind: "conversation" | "agent" | "session" }>;

function conversationPrefix(prefix: string, sid: string): boolean {
  return prefix.length >= 8 && sid.startsWith(prefix);
}

function bareSessionLabel(label: string, href: string, route: SessionLinkRoute): boolean {
  if (label === route.sid || label === href) return true;
  if (route.kind === "conversation" && conversationPrefix(label, route.sid)) return true;
  if (!label.startsWith("/") && !label.includes("://")) return false;
  const written = linkRoute(rootChatURL(label) ?? label);
  if (route.kind === "conversation") {
    return written.kind === "conversation" && written.sid === route.sid &&
      (!written.mid || written.mid === route.mid) && (!written.manager || sameManager(written.manager, route.manager));
  }
  return (written.kind === "agent" || written.kind === "session") && written.sid === route.sid && written.mid === route.mid;
}

function sessionsOn(sessions: State["sessions"], mid: string): Session[] {
  return Object.hasOwn(sessions, mid) ? sessions[mid] : [];
}

function cachedConversation({ sessions, assistant, sessionSummaries }: State, { sid, mid }: Extract<SessionLinkRoute, { kind: "conversation" }>, manager?: string): Session | undefined {
  const profile = assistant?.conversations;
  const lists = [...(mid ? [sessionsOn(sessions, mid)] : Object.values(sessions)), profile, sessionSummaries];
  let match: Session | undefined;
  let owner: string | undefined;
  let exact = false;
  let ambiguous = false;
  for (const rows of lists) {
    if (!rows) continue;
    const fromProfile = rows === profile;
    for (const row of rows) {
      if (row.deleted || (!fromProfile && !row.assistant) || (mid && row.machine_id !== mid)) continue;
      const rowExact = row.session_id === sid;
      if (!rowExact && (exact || !conversationPrefix(sid, row.session_id))) continue;
      const rowOwner = row.manager ?? (fromProfile ? assistant?.manager : undefined);
      if (manager && !sameManager(rowOwner, manager)) continue;
      if (!match || (rowExact && !exact)) {
        match = row;
        owner = rowOwner;
        exact = rowExact;
        ambiguous = false;
      } else if (match.session_id !== row.session_id || match.machine_id !== row.machine_id || !sameManager(owner, rowOwner)) {
        ambiguous = true;
      } else if ((row.rev ?? 0) > (match.rev ?? 0)) {
        match = row;
      }
    }
  }
  return ambiguous ? undefined : match;
}

function CachedSessionLink({ route, link, manager, glyph }: { route: SessionLinkRoute; link: Anchor; manager?: string; glyph: IconName }) {
  const title = useStore((state) => {
    if (route.kind === "conversation") {
      const row = cachedConversation(state, route, route.manager ?? manager);
      if (!row) return undefined;
      const name = conversationTitle(row);
      return name === t("assistant-conversations.untitled") || name === row.session_id ? undefined : name;
    }
    const { mid, sid } = route;
    const detail = sessionsOn(state.sessions, mid).find((row) => row.session_id === sid);
    const listed = state.sessionSummaries.find((row) => row.machine_id === mid && row.session_id === sid);
    const row = detail && (detail.rev ?? 0) >= (listed?.rev ?? 0) ? detail : listed;
    return row && !row.deleted ? sessionTitle(row) : undefined;
  });
  return cloneElement(link, { className: "entity-link", title: title ? route.sid : link.props.title }, prefixGlyph(title || link.props.children, glyph));
}

export function decorate(link: Anchor, href: string, manager?: string) {
  const route = linkRoute(href);
  const glyph = glyphs[route.kind];
  if (!glyph) return link;
  const { children } = link.props;
  const label = typeof children === "string" ? children.trim() : undefined;
  if (route.kind === "task" && route.id.startsWith("todo_") && label &&
      (label === route.id || label === href || label === `/todos/${route.id}`)) {
    return <CachedTodoLink link={link} id={route.id} manager={route.manager ?? manager} />;
  }
  if ((route.kind === "conversation" || route.kind === "agent" || route.kind === "session") &&
      label && bareSessionLabel(label, href, route)) {
    return <CachedSessionLink route={route} link={link} manager={manager} glyph={glyph} />;
  }
  return cloneElement(link, { className: "entity-link" }, prefixGlyph(children, glyph));
}
