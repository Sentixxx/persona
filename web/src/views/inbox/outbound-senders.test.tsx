// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const apiMock = vi.hoisted(() => vi.fn<(path: string, init?: { headers?: Record<string, string>; dedupe?: boolean }) => Promise<unknown>>());
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: apiMock,
}));

import { setToken } from "../../lib/api";
import type { InboxItem } from "../../lib/inbox";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import type { SenderOption } from "../../lib/types";
import {
  fetchInboxSenders,
  invalidateInboxSenders,
  isEligibleInboxSenderItem,
  isEligibleSenderSource,
  MAX_SENDERS_CACHE_ENTRIES,
  resetInboxSendersCacheForTests,
  SENDERS_TTL_MS,
  useInboxSenders,
  type UseInboxSendersResult,
} from "./outbound-senders";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const botOpt: SenderOption = {
  key: "larkcli:bot",
  label: "Bot",
  connector: "larkcli",
  identity: "bot",
  chat_scope: "group",
};

const userOpt: SenderOption = {
  key: "lark:acct:1:user",
  label: "Personal",
  connector: "lark",
  identity: "user",
  chat_scope: "group",
};

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const baseItem = (patch: Partial<InboxItem> = {}): InboxItem => ({
  id: "lark:7001:10",
  source: "lark",
  kind: "group",
  account: "feishu",
  account_name: "Lark",
  title: "Example Group",
  preview: "Hello",
  count: 1,
  lark: { feed_id: "7001", is_group: true },
  ...patch,
});

describe("outbound-senders eligibility, cache, dedup, invalidation, and hook races", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    resetManagerChoice();
    resetInboxSendersCacheForTests();
    apiMock.mockReset();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    resetInboxSendersCacheForTests();
    resetManagerChoice();
    vi.useRealTimers();
  });

  it("identifies only eligible open IM items and skips mail/doc/moment/github/done/read-only", () => {
    expect(isEligibleInboxSenderItem(baseItem())).toBe(true);
    expect(isEligibleInboxSenderItem(baseItem({
      id: "cli:1",
      source: "larkcli",
      lark: undefined,
      connector: { thread: "larkcli:chat:oc_example", can_reply: true },
    }))).toBe(true);

    // Non-IM, done, read-only, or malformed items are skipped.
    expect(isEligibleInboxSenderItem(undefined)).toBe(false);
    expect(isEligibleInboxSenderItem(baseItem({ done_at: "2026-11-30T00:00:00Z" }))).toBe(false);
    expect(isEligibleInboxSenderItem(baseItem({ source: "mail", lark: undefined, mail: { account_id: "a", uids: [1] } }))).toBe(false);
    expect(isEligibleInboxSenderItem(baseItem({ lark: undefined, doc: { url: "https://example.com", type: "docx", notice: "comment" } }))).toBe(false);
    expect(isEligibleInboxSenderItem(baseItem({ lark: undefined, moment: { post_id: "p1" } }))).toBe(false);
    expect(isEligibleInboxSenderItem(baseItem({
      source: "github",
      lark: undefined,
      connector: { thread: "org/repo#1", can_reply: true },
    }))).toBe(false);
    expect(isEligibleInboxSenderItem(baseItem({
      source: "larkcli",
      lark: undefined,
      connector: { thread: "larkcli:chat:oc_example", can_reply: false },
    }))).toBe(false);
    expect(isEligibleInboxSenderItem(baseItem({ lark: { feed_id: "   ", is_group: false } }))).toBe(false);

    expect(isEligibleSenderSource("lark")).toBe(true);
    expect(isEligibleSenderSource("larkcli")).toBe(true);
    expect(isEligibleSenderSource("mail")).toBe(false);
    expect(isEligibleSenderSource("github")).toBe(false);
    expect(isEligibleSenderSource(undefined)).toBe(false);
  });

  it("caches responses for 30s TTL, deduplicates in-flight promises, and passes version + manager headers", async () => {
    vi.useFakeTimers();
    const pending = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockReturnValueOnce(pending.promise);

    const p1 = fetchInboxSenders({ itemId: "lark:7001:10", manager: "team-a", version: 3 });
    const p2 = fetchInboxSenders({ itemId: "lark:7001:10", manager: "team-a", version: 3 });
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock).toHaveBeenCalledWith("/inbox/lark:7001:10/senders?version=3", {
      headers: { "X-Persona-Manager": "team-a" },
      dedupe: false,
    });

    pending.resolve({ options: [botOpt, userOpt], default_sender: botOpt.key });
    const [r1, r2] = await Promise.all([p1, p2]);
    expect(r1).toEqual({ options: [botOpt, userOpt], defaultSender: botOpt.key });
    expect(r2).toEqual(r1);

    // Within 30s TTL -> serves from cache with zero network requests.
    vi.advanceTimersByTime(SENDERS_TTL_MS - 1_000);
    const r3 = await fetchInboxSenders({ itemId: "lark:7001:10", manager: "team-a", version: 3 });
    expect(r3).toEqual(r1);
    expect(apiMock).toHaveBeenCalledTimes(1);

    // Past 30s TTL -> re-fetches.
    vi.advanceTimersByTime(2_000);
    apiMock.mockResolvedValueOnce({ options: [userOpt], default_sender: userOpt.key });
    const r4 = await fetchInboxSenders({ itemId: "lark:7001:10", manager: "team-a", version: 3 });
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(r4).toEqual({ options: [userOpt], defaultSender: userOpt.key });
  });

  it("prevents stale pre-invalidation in-flight responses from poisoning fresh cache", async () => {
    const stale = deferred<{ options: SenderOption[]; default_sender: string }>();
    const fresh = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockReturnValueOnce(stale.promise).mockReturnValueOnce(fresh.promise);

    const pStale = fetchInboxSenders({ itemId: "lark:7001:10" });
    invalidateInboxSenders("lark:7001:10");
    const pFresh = fetchInboxSenders({ itemId: "lark:7001:10" });
    expect(apiMock).toHaveBeenCalledTimes(2);

    fresh.resolve({ options: [userOpt], default_sender: userOpt.key });
    await pFresh;

    // Late resolution of pre-invalidation request must NOT overwrite fresh cache.
    stale.resolve({ options: [botOpt], default_sender: botOpt.key });
    await pStale;

    const cached = await fetchInboxSenders({ itemId: "lark:7001:10" });
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(cached).toEqual({ options: [userOpt], defaultSender: userOpt.key });
  });

  it("caps in-memory cache size to MAX_SENDERS_CACHE_ENTRIES", async () => {
    apiMock.mockResolvedValue({ options: [botOpt], default_sender: botOpt.key });
    for (let i = 0; i < MAX_SENDERS_CACHE_ENTRIES + 5; i++) {
      await fetchInboxSenders({ itemId: `lark:cap:${i}` });
    }
    expect(apiMock).toHaveBeenCalledTimes(MAX_SENDERS_CACHE_ENTRIES + 5);

    // Oldest entry (0) was evicted -> re-fetches.
    await fetchInboxSenders({ itemId: "lark:cap:0" });
    expect(apiMock).toHaveBeenCalledTimes(MAX_SENDERS_CACHE_ENTRIES + 6);

    // Newest entry is still cached -> zero extra calls.
    await fetchInboxSenders({ itemId: `lark:cap:${MAX_SENDERS_CACHE_ENTRIES + 4}` });
    expect(apiMock).toHaveBeenCalledTimes(MAX_SENDERS_CACHE_ENTRIES + 6);
  });

  it("skips network when disabled, ignores stale responses on item/version switch, and refreshes on focus & invalidation", async () => {
    let latest!: UseInboxSendersResult;
    function Probe(props: { itemId?: string; version?: number; enabled: boolean }) {
      latest = useInboxSenders(props);
      return null;
    }

    // Disabled -> zero requests.
    await act(async () => root.render(<Probe itemId="mail:1" enabled={false} />));
    expect(apiMock).not.toHaveBeenCalled();
    expect(latest.options).toEqual([]);

    // Switch item while first request is still pending -> stale response ignored, no cross-item bleed.
    const reqA = deferred<{ options: SenderOption[]; default_sender: string }>();
    const reqB = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockReturnValueOnce(reqA.promise).mockReturnValueOnce(reqB.promise);

    await act(async () => root.render(<Probe itemId="lark:itemA:1" version={1} enabled />));
    expect(latest.loading).toBe(true);

    await act(async () => root.render(<Probe itemId="lark:itemB:2" version={2} enabled />));
    expect(latest.options).toEqual([]);

    await act(async () => {
      reqA.resolve({ options: [botOpt], default_sender: botOpt.key });
      await Promise.resolve();
    });
    expect(latest.options).toEqual([]);

    await act(async () => {
      reqB.resolve({ options: [userOpt], default_sender: userOpt.key });
      await Promise.resolve();
    });
    expect(latest.options).toEqual([userOpt]);
    expect(latest.defaultSender).toBe(userOpt.key);

    // Explicit invalidation triggers a forced refresh on mounted hook.
    apiMock.mockResolvedValueOnce({ options: [botOpt, userOpt], default_sender: botOpt.key });
    await act(async () => {
      invalidateInboxSenders("lark:itemB:2");
      await Promise.resolve();
    });
    expect(latest.options).toEqual([botOpt, userOpt]);
    expect(latest.defaultSender).toBe(botOpt.key);

    // Window focus triggers refresh; transient failure preserves existing options rather than dropping guards.
    apiMock.mockRejectedValueOnce(new Error("offline"));
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
      await Promise.resolve();
    });
    expect(latest.options).toEqual([botOpt, userOpt]);

    // Successful focus refresh applies fresh options.
    apiMock.mockResolvedValueOnce({ options: [{ ...botOpt, disabled: true, unavailable_reason: "Removed" }], default_sender: botOpt.key });
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
      await Promise.resolve();
    });
    expect(latest.options[0].disabled).toBe(true);
  });

  it("shares one fresh request across sibling mounted hooks on invalidation and focus", async () => {
    let first!: UseInboxSendersResult;
    let second!: UseInboxSendersResult;
    function Sibling({ slot }: { slot: 1 | 2 }) {
      const res = useInboxSenders({ itemId: "lark:shared:1", version: 2, enabled: true });
      if (slot === 1) first = res;
      else second = res;
      return null;
    }

    apiMock.mockResolvedValueOnce({ options: [botOpt], default_sender: botOpt.key });
    await act(async () => {
      root.render(<><Sibling slot={1} /><Sibling slot={2} /></>);
      await Promise.resolve();
    });
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock.mock.calls[0][1]).toMatchObject({ dedupe: false });
    expect(first.options).toEqual([botOpt]);
    expect(second.options).toEqual([botOpt]);

    // Invalidation clears cache once and both siblings attach to ONE shared fresh request.
    const nextReq = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockReturnValueOnce(nextReq.promise);
    await act(async () => {
      invalidateInboxSenders("lark:shared:1");
      await Promise.resolve();
    });
    expect(apiMock).toHaveBeenCalledTimes(2);
    expect(first.loading).toBe(true);
    expect(second.loading).toBe(true);
    await act(async () => {
      nextReq.resolve({ options: [userOpt], default_sender: userOpt.key });
      await Promise.resolve();
    });
    expect(first.options).toEqual([userOpt]);
    expect(second.options).toEqual([userOpt]);

    // Window focus also issues ONE shared fresh request for sibling hooks on the same key.
    const focusReq = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockReturnValueOnce(focusReq.promise);
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
      await Promise.resolve();
    });
    expect(apiMock).toHaveBeenCalledTimes(3);
    await act(async () => {
      focusReq.resolve({ options: [botOpt, userOpt], default_sender: botOpt.key });
      await Promise.resolve();
    });
    expect(first.options).toEqual([botOpt, userOpt]);
    expect(second.options).toEqual([botOpt, userOpt]);
  });

  it("normalizes default-manager and header scopes and clears cache on credential or default-manager change", async () => {
    const sendersCalls = () => apiMock.mock.calls.filter(([p]) => p.includes("/senders"));
    setRosterDefault("assistant");
    apiMock.mockImplementation(async (path) => {
      if (path.includes("/senders")) return { options: [botOpt], default_sender: botOpt.key };
      return {};
    });

    // Implicit default manager and explicit default header share one cache entry.
    const r1 = await fetchInboxSenders({ itemId: "lark:scope:1" });
    const r2 = await fetchInboxSenders({
      itemId: "lark:scope:1",
      headers: { [MANAGER_HEADER]: "assistant" },
    });
    expect(sendersCalls()).toHaveLength(1);
    expect(r2).toEqual(r1);

    // Explicit non-default X-Persona-Manager header gets its own cache scope and invalidation matches it.
    apiMock.mockImplementation(async (path) => {
      if (path.includes("/senders")) return { options: [userOpt], default_sender: userOpt.key };
      return {};
    });
    const rMgrB = await fetchInboxSenders({
      itemId: "lark:scope:1",
      headers: { [MANAGER_HEADER]: "mgr-b" },
    });
    expect(sendersCalls()).toHaveLength(2);
    expect(rMgrB).toEqual({ options: [userOpt], defaultSender: userOpt.key });

    // Invalidating default scope does not evict mgr-b; invalidating mgr-b evicts only mgr-b.
    invalidateInboxSenders("lark:scope:1", "assistant");
    await fetchInboxSenders({ itemId: "lark:scope:1", headers: { [MANAGER_HEADER]: "mgr-b" } });
    expect(sendersCalls()).toHaveLength(2);
    invalidateInboxSenders("lark:scope:1", "mgr-b");
    await fetchInboxSenders({ itemId: "lark:scope:1", headers: { [MANAGER_HEADER]: "mgr-b" } });
    expect(sendersCalls()).toHaveLength(3);

    // Credential change clears cache (and drops stale in-flight entries).
    setToken("tok-new-session");
    await fetchInboxSenders({ itemId: "lark:scope:1", headers: { [MANAGER_HEADER]: "mgr-b" } });
    expect(sendersCalls()).toHaveLength(4);

    // Default manager change clears cache too.
    setRosterDefault("mgr-b");
    await fetchInboxSenders({ itemId: "lark:scope:1", headers: { [MANAGER_HEADER]: "mgr-b" } });
    expect(sendersCalls()).toHaveLength(5);
  });
});
