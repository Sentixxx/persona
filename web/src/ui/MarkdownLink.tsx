import { Children, cloneElement, isValidElement, type ComponentProps, type ReactElement, type ReactNode } from "react";
import { linkRoute, type LinkRoute } from "../lib/links";
import { sameManager } from "../lib/manager-choice";
import { useStore } from "../lib/store";
import { Icon, type IconName } from "./icons";
import "./markdown-links.css";

type Anchor = ReactElement<ComponentProps<"a">>;
const glyphs: Partial<Record<LinkRoute["kind"], IconName>> = {
  task: "todo",
  agent: "agent",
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
  return cloneElement(link, { className: "entity-link" }, prefixGlyph(children, glyph));
}
