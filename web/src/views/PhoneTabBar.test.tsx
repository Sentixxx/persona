// The phone's tab bar (views/PhoneTabBar.tsx), rendered statically (tests run in zh-Hans).
import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import en from "../i18n/locales/en/shellswitch.json";
import enLook from "../i18n/locales/en/ui-look.json";
import ja from "../i18n/locales/ja/shellswitch.json";
import jaLook from "../i18n/locales/ja/ui-look.json";
import zhHans from "../i18n/locales/zh-Hans/shellswitch.json";
import zhHansLook from "../i18n/locales/zh-Hans/ui-look.json";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  const kept = new Map<string, string>();
  g.localStorage = { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v), removeItem: (k: string) => void kept.delete(k) };
});

import { PhoneTabBarView, phoneTabOf } from "./PhoneTabBar";

describe("the phone's tab bar", () => {
  it("is on the four main places only", () => {
    expect(phoneTabOf({ name: "persona" })).toBe("assistant");
    expect(phoneTabOf({ name: "persona", sid: "main1" }, "main1")).toBe("assistant");
    expect(phoneTabOf({ name: "persona", sid: "other" }, "main1")).toBeUndefined();
    expect(phoneTabOf({ name: "agent-list" })).toBe("agents");
    expect(phoneTabOf({ name: "history", origin: "external" })).toBe("external");
    expect(phoneTabOf({ name: "history" })).toBeUndefined();
    expect(phoneTabOf({ name: "history", origin: "lark_agent" })).toBeUndefined();
    expect(phoneTabOf({ name: "settings" })).toBe("settings");
    expect(phoneTabOf({ name: "todos" } as never)).toBeUndefined();
    expect(phoneTabOf({ name: "home" })).toBeUndefined();
  });

  it("links the four places and marks the current one when an external conversation exists", () => {
    const html = renderToStaticMarkup(<PhoneTabBarView tab="external" waiting={0} showExternal />);
    expect(html).toMatch(/<a href="\/" aria-label="助手"/);
    expect(html).toMatch(/<a href="\/agents" aria-label="Agents"/);
    expect(html).toMatch(/<a href="\/history\/external" aria-current="page" aria-label="渠道对话"/);
    expect(html).toMatch(/<a href="\/settings" aria-label="设置"/);
    expect(html.match(/<a /g)).toHaveLength(4);
    expect(html).toContain("data-phone-tabs");
    expect(html).toContain("lg:hidden");
  });

  it("omits Channel chats when no external conversation exists", () => {
    const html = renderToStaticMarkup(<PhoneTabBarView tab="assistant" waiting={0} />);
    expect(html.match(/<a /g)).toHaveLength(3);
    expect(html).not.toContain("/history/external");
    expect(html).toMatch(/<a href="\/settings" aria-label="设置"/);
  });

  it("keeps the current Channel chats page visible if its source has gone", () => {
    const html = renderToStaticMarkup(<PhoneTabBarView tab="external" waiting={0} />);
    expect(html.match(/<a /g)).toHaveLength(4);
    expect(html).toMatch(/<a href="\/history\/external" aria-current="page" aria-label="渠道对话"/);
  });

  it("ships the plain Channel chats label in every language", () => {
    expect(en.external).toBe("Channel chats");
    expect(zhHans.external).toBe("渠道对话");
    expect(ja.external).toBe("チャンネル会話");
  });

  it("describes the conditional tab correctly in Settings in every language", () => {
    expect(enLook.phone_nav_hint).toContain("with Channel chats when an external source has opened a conversation");
    expect(enLook.phone_nav_hint).not.toContain("External");
    expect(zhHansLook.phone_nav_hint).toContain("有外部来源开启的对话时，还会显示「渠道对话」");
    expect(jaLook.phone_nav_hint).toContain("外部ソースが開いた会話がある場合は「チャンネル会話」も表示します");
  });

  it("carries the agents waiting for you on Agents, none at 0", () => {
    expect(renderToStaticMarkup(<PhoneTabBarView tab="assistant" waiting={2} />)).toContain('aria-label="Agents，2 个需要你"');
    expect(renderToStaticMarkup(<PhoneTabBarView tab="assistant" waiting={0} />)).not.toContain("需要你");
  });

  it("includes Messages as a first-class tab only when Messages on Home is enabled", () => {
    expect(phoneTabOf({ name: "messages", path: [] }, undefined, false)).toBeUndefined();
    expect(phoneTabOf({ name: "messages", path: [] }, undefined, true)).toBe("messages");
    expect(phoneTabOf({ name: "messages", path: ["source", "community_dm", "c1"] }, undefined, true)).toBeUndefined();
    const html = renderToStaticMarkup(<PhoneTabBarView tab="messages" waiting={0} showMessages showExternal />);
    expect(html).toMatch(/<a href="\/messages" aria-current="page" aria-label="消息"/);
    expect(html.match(/<a /g)).toHaveLength(5);
  });
});
