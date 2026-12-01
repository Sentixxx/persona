// @vitest-environment jsdom
// Hub-relayed answers (`kind: "routed"`, `body.relay: "answer"`, #19825) render as a compact single-line expandable
// capsule like `AnsweredLine`, while user-typed routed messages stay right-aligned user bubbles and Persona's own
// routed messages stay `SentLine`.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { type FeedItem } from "../../lib/feed";
import { closePanel, getPanel } from "../../lib/panel";
import { refresh } from "../../lib/store";
import { FeedLineView } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const now = Date.now();
const iso = (ms: number) => new Date(now + ms).toISOString();
const TODO = { id: "todo-relayed", title: "升级转发胶囊", created_at: iso(-60_000), updated_at: iso(-60_000) };

let host: HTMLDivElement;
let root: Root;
const click = (el: Element | null) => act(() => (el as HTMLElement).click());
const renderFeed = (item: FeedItem, simplified = false) => act(() => root.render(<FeedLineView key={item.id} item={item} simplified={simplified} />));

beforeEach(async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn((url: string) =>
      Promise.resolve(
        new Response(JSON.stringify(String(url).includes("/todos") ? { todos: [TODO] } : {}), {
          headers: { "Content-Type": "application/json" },
        }),
      ),
    ),
  );
  await refresh();
  closePanel();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  vi.unstubAllGlobals();
});

describe("Relayed answer compact capsule (#19825)", () => {
  it("renders a compact expandable capsule with structured answer, expands full text, and opens the task on title click", () => {
    const fullText = "用户选了这个做法：\n方案 A（先发 Server + Web）\n（会带来：Android/Apple 后续对齐）\n\n照这个接着做。";
    const item: FeedItem = {
      id: "f-relayed-new",
      conversation: "c1",
      at: iso(0),
      kind: "routed",
      ref: TODO.id,
      body: { relay: "answer", answer: "方案 A（先发 Server + Web）", text: fullText },
    };

    renderFeed(item, true);

    const capsule = host.querySelector('[data-testid="relayed-answer-line"]');
    expect(capsule).not.toBeNull();
    expect(capsule?.className).toContain("self-start");
    expect(capsule?.className).toContain("rounded-full");
    expect(host.innerHTML).not.toContain("items-end");
    expect(host.querySelector('[data-testid="sent-line"]')).toBeNull();

    const toggle = host.querySelector('[aria-expanded="false"]');
    expect(toggle).not.toBeNull();
    expect(toggle?.textContent).toBe("· 方案 A（先发 Server + Web）");
    expect(host.textContent).toContain("升级转发胶囊");
    expect(host.textContent).not.toContain("会带来：Android/Apple 后续对齐");
    expect(host.querySelector('[data-testid="answered-detail"]')).toBeNull();

    // Clicking the task title opens the task without expanding the capsule.
    const titleButton = [...host.querySelectorAll("button")].find((b) => b.textContent === "升级转发胶囊") ?? null;
    expect(titleButton).not.toBeNull();
    click(titleButton);
    expect(getPanel()).toMatchObject({ kind: "task", todo: TODO.id });
    expect(host.querySelector('[aria-expanded="false"]')).not.toBeNull();

    // Clicking the toggle expands to reveal the full relayed text.
    click(toggle);
    expect(host.querySelector('[aria-expanded="true"]')).not.toBeNull();
    expect(capsule?.className).toContain("rounded-card");
    const detail = host.querySelector('[data-testid="answered-detail"]');
    expect(detail?.textContent).toBe(fullText);

    // Clicking again folds it back.
    click(host.querySelector('[aria-expanded="true"]'));
    expect(host.querySelector('[aria-expanded="false"]')).not.toBeNull();
    expect(capsule?.className).toContain("rounded-full");
  });

  it("falls back cleanly for historical relay=answer records without the structured answer field across zh/en/ja", () => {
    const samples = [
      { id: "hist-zh", text: "用户选了推荐的做法：\n先灰度 10%\n\n照这个接着做。", want: "· 先灰度 10%", hidden: "用户选了推荐的做法" },
      { id: "hist-en", text: "The user chose this option:\nShip Server + Web\n(what it leads to: fast review)\n\nGo on with it.", want: "· Ship Server + Web", hidden: "fast review" },
      { id: "hist-ja", text: "ユーザーはこの選択肢を選びました：\n案Aで進める\n（結果：コンパクト表示）\n\nこのとおり進めてください。", want: "· 案Aで進める", hidden: "コンパクト表示" },
    ];
    for (const s of samples) {
      const item: FeedItem = { id: s.id, conversation: "c1", at: iso(0), kind: "routed", ref: TODO.id, body: { relay: "answer", text: s.text } };
      renderFeed(item, true);
      const toggle = host.querySelector('[aria-expanded="false"]');
      expect(toggle?.textContent, s.id).toBe(s.want);
      expect(host.textContent, s.id).not.toContain(s.hidden);
      click(toggle);
      expect(host.querySelector('[data-testid="answered-detail"]')?.textContent, s.id).toBe(s.text);
      click(host.querySelector('[aria-expanded="true"]'));
    }
  });

  it("shows fallback label and disables expansion when historical relay body is empty", () => {
    const item: FeedItem = { id: "hist-empty", conversation: "c1", at: iso(0), kind: "routed", ref: TODO.id, body: { relay: "answer" } };
    renderFeed(item, true);
    expect(host.querySelector('[data-testid="relayed-answer-line"]')).not.toBeNull();
    expect(host.textContent).toContain("· 已回复");
    expect(host.querySelector("[aria-expanded]")).toBeNull();
  });

  it("keeps user-typed routed messages as right-aligned bubbles and assistant-sent routed messages as SentLine", () => {
    const directUser: FeedItem = {
      id: "f-user",
      conversation: "c1",
      at: iso(0),
      kind: "routed",
      ref: TODO.id,
      body: { text: "顺便检查一下超时重试" },
    };
    renderFeed(directUser, true);
    expect(host.querySelector('[data-testid="relayed-answer-line"]')).toBeNull();
    expect(host.querySelector('[data-testid="sent-line"]')).toBeNull();
    expect(host.innerHTML).toContain("items-end");
    expect(host.textContent).toContain("对「升级转发胶囊」说");
    expect(host.textContent).toContain("顺便检查一下超时重试");

    const byPersona: FeedItem = {
      id: "f-persona",
      conversation: "c1",
      at: iso(0),
      kind: "routed",
      ref: TODO.id,
      body: { from: "assistant", text: "补充单元测试\n覆盖边界条件" },
    };
    renderFeed(byPersona, true);
    expect(host.querySelector('[data-testid="sent-line"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="relayed-answer-line"]')).toBeNull();
    expect(host.innerHTML).not.toContain("items-end");
  });
});
