// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { formatTokens } from "../../lib/tokens";
import { api } from "../../lib/api";
import { apiOp } from "../../lib/ops";
import type { PromptCache } from "../../lib/prompt-cache-wire";
import { reset } from "../../lib/store";
import { forgetPrices } from "../../lib/turn-cost";
import type { Session } from "../../lib/types";
import { PromptCacheNotice } from "./PromptCacheNotice";

vi.mock("../../lib/router", async (original) => ({
  ...(await original<typeof import("../../lib/router")>()),
  navigate: vi.fn(),
}));
vi.mock("../../lib/api", async (original) => ({
  ...(await original<typeof import("../../lib/api")>()),
  api: vi.fn(),
}));
vi.mock("../../lib/ops", async (original) => ({
  ...(await original<typeof import("../../lib/ops")>()),
  apiOp: vi.fn(),
}));
vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: vi.fn(),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const agent: Session = { machine_id: "studio", session_id: "s1", title: "Refactor", cwd: "/project", status: "idle", model: "claude-opus-5-5" };
const hour: PromptCache = { expires_at: "2026-11-29T10:00:00Z", ttl: "one_hour", rewrite_tokens: 300_000 };
const price = { input: 4, output: 20, cache_read: 0.2, cache_write: 5, cache_write_1h: 8 };
let host: HTMLDivElement;
let root: Root;
const notice = () => host.querySelector("[data-prompt-cache-notice]");
const button = (label: string) => [...notice()!.querySelectorAll("button")].find((b) => b.textContent === label || b.getAttribute("aria-label") === label);

beforeEach(() => {
  reset();
  vi.clearAllMocks();
  forgetPrices();
  localStorage.clear();
  vi.mocked(api).mockImplementation(async (path: string) => (path === "/launchers/catalog" ? { models: [{ id: "claude-opus-5-5", price }] } : {}) as never);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
});

const show = (s: Session, cache: PromptCache, onCompact?: () => Promise<boolean>) =>
  act(async () => root.render(<PromptCacheNotice key={s.session_id} session={s} cache={cache} onCompact={onCompact} />));

describe("expired prompt cache notice", () => {
  it("says how long it idled and about how much more the next message costs", async () => {
    await show(agent, hour);
    expect(notice()?.textContent).not.toMatch(/\d\.0\b/); // the compaction divider's counts: 30 万, 300K
    expect(notice()?.textContent).toContain(t("chat-promptcache.one_hour"));
    expect(notice()?.textContent).toContain(t("chat-promptcache.detail_cost", { tokens: formatTokens(300_000), cost: "$2.34" }));
  });

  it.each([["five_minutes", "chat-promptcache.five_minutes"], ["unreported", "chat-promptcache.unreported"], ["one_day", "chat-promptcache.unreported"]] as const)(
    "names the %s lifetime", async (ttl, key) => {
      await show(agent, { ...hour, ttl: ttl as PromptCache["ttl"] });
      expect(notice()?.textContent).toContain(t(key));
    });

  it("says only the tokens when the catalog has no price for the model", async () => {
    await show({ ...agent, model: "gateway/house-model" }, hour);
    expect(notice()?.textContent).toContain(t("chat-promptcache.detail_tokens", { tokens: formatTokens(300_000) }));
    expect(notice()?.textContent).not.toContain("$");
  });

  it("hides until a later reply's cache expires once dismissed, in this browser", async () => {
    await show(agent, hour);
    await act(async () => button(t("chat-promptcache.dismiss"))!.click());
    expect(notice()).toBeNull();
    await show(agent, hour);
    expect(notice()).toBeNull();
    await show(agent, { ...hour, expires_at: "2026-11-29T12:00:00Z" });
    expect(notice()).not.toBeNull();
    expect(api).not.toHaveBeenCalledWith(expect.stringContaining("dismiss"), expect.anything());
  });

  it("compacts first through the composer, and offers no compaction when the composer cannot send", async () => {
    const onCompact = vi.fn().mockResolvedValue(true);
    await show(agent, hour, onCompact);
    await act(async () => button(t("chat-promptcache.compact"))!.click());
    expect(onCompact).toHaveBeenCalledOnce();
    expect(notice()).toBeNull();
    localStorage.clear();
    await show({ ...agent, session_id: "s2" }, hour);
    expect(button(t("chat-promptcache.compact"))).toBeUndefined();
  });

  it("continues in a new chat with the existing hand-off", async () => {
    vi.mocked(apiOp).mockResolvedValueOnce({ session: { ...agent, session_id: "fresh" } });
    await show(agent, hour);
    await act(async () => button(t("chat-contextrestart.continue"))!.click());
    expect(apiOp).toHaveBeenCalledWith("/sessions/studio/s1/continue-in-new-chat", expect.objectContaining({ method: "POST" }));
    expect(notice()).toBeNull();
  });
});
