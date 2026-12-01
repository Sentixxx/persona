// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const apiMock = vi.hoisted(() => vi.fn<(path: string, init?: { headers?: Record<string, string>; dedupe?: boolean }) => Promise<unknown>>());
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: apiMock,
}));

import { ApiError, setToken } from "../../lib/api";
import type { InboxItem } from "../../lib/inbox";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import type { SenderOption } from "../../lib/types";
import {
  fetchInboxSenders,
  fetchMessagingSenders,
  invalidateInboxSenders,
  invalidateMessagingSenders,
  isAlternateMessagingSender,
  isConfirmedUndeliveredError,
  isEligibleInboxSenderItem,
  isEligibleSenderSource,
  MAX_SENDERS_CACHE_ENTRIES,
  outboundAttemptFingerprint,
  resetInboxSendersCacheForTests,
  SENDERS_TTL_MS,
  sendMessagingOutbound,
  shouldInvalidateMessagingSenders,
  toMessagingOutboundMentions,
  useInboxSenders,
  useMessagingSenders,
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

  it("fetchMessagingSenders uses dedupe:false, isolates query params (account/reply_to/thread), caches 30s, and fails open on 404", async () => {
    vi.useFakeTimers();
    const pending = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockReturnValueOnce(pending.promise);

    // Concurrent calls on same key deduplicate into one request with dedupe:false
    const p1 = fetchMessagingSenders({ source: "lark", conversationId: "7001", account: "2", replyTo: "m1", thread: true });
    const p2 = fetchMessagingSenders({ source: "lark", conversationId: "7001", account: "2", replyTo: "m1", thread: true });
    expect(apiMock).toHaveBeenCalledTimes(1);
    expect(apiMock).toHaveBeenCalledWith(
      "/messaging/lark/conversations/7001/senders?account=2&reply_to=m1&thread=1",
      { headers: undefined, dedupe: false },
    );
    pending.resolve({ options: [userOpt, { ...botOpt, disabled: true, unavailable_reason: "Thread unsupported" }], default_sender: userOpt.key });
    const [r1, r2] = await Promise.all([p1, p2]);
    expect(r1).toEqual(r2);
    expect(r1?.defaultSender).toBe(userOpt.key);

    // Within 30s TTL -> cached
    vi.advanceTimersByTime(SENDERS_TTL_MS - 1_000);
    await fetchMessagingSenders({ source: "lark", conversationId: "7001", account: "2", replyTo: "m1", thread: true });
    expect(apiMock).toHaveBeenCalledTimes(1);

    // Changing thread=false or account or replyTo hits distinct cache keys
    apiMock.mockResolvedValueOnce({ options: [userOpt, botOpt], default_sender: userOpt.key });
    await fetchMessagingSenders({ source: "lark", conversationId: "7001", account: "2", replyTo: "m1", thread: false });
    expect(apiMock).toHaveBeenLastCalledWith(
      "/messaging/lark/conversations/7001/senders?account=2&reply_to=m1",
      { headers: undefined, dedupe: false },
    );

    // thread=true without replyTo must NEVER emit thread=1
    apiMock.mockResolvedValueOnce({ options: [userOpt], default_sender: userOpt.key });
    await fetchMessagingSenders({ source: "lark", conversationId: "7001", account: "2", thread: true });
    expect(apiMock).toHaveBeenLastCalledWith(
      "/messaging/lark/conversations/7001/senders?account=2",
      { headers: undefined, dedupe: false },
    );

    // Past 30s TTL -> re-fetches
    vi.advanceTimersByTime(2_000);
    apiMock.mockResolvedValueOnce({ options: [userOpt], default_sender: userOpt.key });
    await fetchMessagingSenders({ source: "lark", conversationId: "7001", account: "2", replyTo: "m1", thread: true });
    expect(apiMock).toHaveBeenCalledTimes(4);

    // 404 on older hub -> resolves to null (fail-open)
    apiMock.mockRejectedValueOnce(new ApiError(404, "not found", { code: "not_found" }));
    const missing = await fetchMessagingSenders({ source: "legacy", conversationId: "c1" });
    expect(missing).toBeNull();
  });

  it("useMessagingSenders re-fetches on replyTo/thread changes, shares focus & invalidation across siblings, and clears on credential/default-manager change", async () => {
    const sendersCalls = () => apiMock.mock.calls.filter(([p]) => p.includes("/senders"));
    setRosterDefault("assistant");
    apiMock.mockReset();
    let first!: UseInboxSendersResult;
    let second!: UseInboxSendersResult;
    function Sibling({ slot, replyTo, thread = false, manager }: { slot: 1 | 2; replyTo?: string; thread?: boolean; manager?: string }) {
      const res = useMessagingSenders({
        source: "lark",
        conversationId: "7002",
        account: "2",
        replyTo,
        thread,
        manager,
        enabled: true,
      });
      if (slot === 1) first = res;
      else second = res;
      return null;
    }

    const initReq = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockImplementation((path) => (path.includes("/senders") ? initReq.promise : Promise.resolve({})));
    await act(async () => {
      root.render(<><Sibling slot={1} /><Sibling slot={2} /></>);
      await Promise.resolve();
    });
    expect(sendersCalls()).toHaveLength(1);
    expect(first.loading).toBe(true);
    expect(second.loading).toBe(true);

    await act(async () => {
      initReq.resolve({ options: [userOpt, botOpt], default_sender: userOpt.key });
      await Promise.resolve();
    });
    expect(first.options).toEqual([userOpt, botOpt]);
    expect(second.options).toEqual([userOpt, botOpt]);

    // Invalidation clears cache and both siblings share ONE fresh request
    const invReq = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockImplementation((path) => (path.includes("/senders") ? invReq.promise : Promise.resolve({})));
    await act(async () => {
      invalidateMessagingSenders("lark", "7002");
      await Promise.resolve();
    });
    expect(sendersCalls()).toHaveLength(2);
    expect(first.loading).toBe(true);
    expect(second.loading).toBe(true);
    await act(async () => {
      invReq.resolve({ options: [userOpt], default_sender: userOpt.key });
      await Promise.resolve();
    });
    expect(first.options).toEqual([userOpt]);
    expect(second.options).toEqual([userOpt]);

    // Window focus issues ONE shared fresh request across both siblings
    const focusReq = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockImplementation((path) => (path.includes("/senders") ? focusReq.promise : Promise.resolve({})));
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
      await Promise.resolve();
    });
    expect(sendersCalls()).toHaveLength(3);
    await act(async () => {
      focusReq.resolve({ options: [userOpt, botOpt], default_sender: userOpt.key });
      await Promise.resolve();
    });
    expect(first.options).toEqual([userOpt, botOpt]);

    // Changing replyTo + thread triggers immediate loading state and new query params
    const threadReq = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.mockImplementation((path) => (path.includes("/senders") ? threadReq.promise : Promise.resolve({})));
    await act(async () => {
      root.render(<><Sibling slot={1} replyTo="m9" thread /><Sibling slot={2} replyTo="m9" thread /></>);
      await Promise.resolve();
    });
    expect(sendersCalls()).toHaveLength(4);
    expect(sendersCalls()[3][0]).toBe("/messaging/lark/conversations/7002/senders?account=2&reply_to=m9&thread=1");
    expect(first.loading).toBe(true);
    await act(async () => {
      threadReq.resolve({ options: [userOpt, { ...botOpt, disabled: true, unavailable_reason: "Thread unsupported" }], default_sender: userOpt.key });
      await Promise.resolve();
    });
    expect(first.options[1].disabled).toBe(true);

    // Credential change and default-manager change both evict messaging cache
    setToken("tok-rotated");
    apiMock.mockImplementation(async (path) => (path.includes("/senders") ? { options: [userOpt], default_sender: userOpt.key } : {}));
    await fetchMessagingSenders({ source: "lark", conversationId: "7002", account: "2", replyTo: "m9", thread: true });
    expect(sendersCalls()).toHaveLength(5);

    setRosterDefault("mgr-2");
    await fetchMessagingSenders({ source: "lark", conversationId: "7002", account: "2", replyTo: "m9", thread: true });
    expect(sendersCalls()).toHaveLength(6);
  });

  it("sendMessagingOutbound posts exact wire JSON fields and helpers enforce native/alternate, mentions, and retry semantics", async () => {
    setRosterDefault("assistant");
    apiMock.mockResolvedValueOnce({ outcome: "sent", message_ref: "om_1", connector: "larkcli" });
    await sendMessagingOutbound("lark", "7001", {
      selected_sender: "larkcli:bot",
      text: "Hi @Alice",
      client_id: "cid-1",
      account: "2",
      reply_to: "m1",
      thread: true,
      mentions: [{ ref: "ou_alice", name: "Alice" }],
    }, "mgr-b");
    expect(apiMock).toHaveBeenCalledWith(
      "/messaging/lark/conversations/7001/outbound?manager=mgr-b",
      {
        method: "POST",
        headers: { [MANAGER_HEADER]: "mgr-b" },
        json: {
          selected_sender: "larkcli:bot",
          text: "Hi @Alice",
          client_id: "cid-1",
          account: "2",
          reply_to: "m1",
          thread: true,
          mentions: [{ ref: "ou_alice", name: "Alice" }],
        },
      },
    );

    // Native vs alternate detection
    expect(isAlternateMessagingSender({ hasOptions: false, defaultKey: "", selected: undefined }, "lark")).toBe(false);
    expect(isAlternateMessagingSender({ hasOptions: true, defaultKey: userOpt.key, selected: userOpt, options: [userOpt, botOpt] }, "lark")).toBe(false);
    expect(isAlternateMessagingSender({ hasOptions: true, defaultKey: userOpt.key, selected: botOpt, options: [userOpt, botOpt] }, "lark")).toBe(true);
    expect(isAlternateMessagingSender({
      hasOptions: true,
      defaultKey: "lark:acct:2:user",
      selected: { ...userOpt, key: "lark:acct:1:user" },
      options: [{ ...userOpt, key: "lark:acct:1:user" }, { ...userOpt, key: "lark:acct:2:user" }],
    }, "lark")).toBe(true);
    expect(isAlternateMessagingSender({ hasOptions: true, defaultKey: "", selected: userOpt, options: [userOpt] }, "lark")).toBe(true);
    // Same connector exposing multiple distinct identities (e.g. larkcli bot + user) always routes via /outbound.
    const larkcliUser: SenderOption = { key: "larkcli:user", label: "Personal (CLI)", connector: "larkcli", identity: "user" };
    expect(isAlternateMessagingSender({
      hasOptions: true,
      defaultKey: "larkcli:user",
      selected: larkcliUser,
      options: [botOpt, larkcliUser],
    }, "larkcli")).toBe(true);

    // Mentions conversion strips invalid/conflicting entries
    expect(toMessagingOutboundMentions([
      { user_id: "ou_1", name: "Alice" },
      { user_id: "ou_1", name: "Alice Duplicate" },
      { user_id: "ou_2", name: "Alice" },
      { user_id: "bad ref", name: "Bad" },
      { user_id: "ou_3", name: "Bad@Name" },
      { user_id: "all", name: "Everyone" },
    ])).toEqual([
      { ref: "ou_1", name: "Alice" },
      { ref: "all", name: "Everyone" },
    ]);

    // Attempt fingerprint changes on text, sender, reply, thread, or mentions edit
    const fp1 = outboundAttemptFingerprint({ selectedSender: "larkcli:bot", text: "hi" });
    expect(outboundAttemptFingerprint({ selectedSender: "larkcli:bot", text: "hi" })).toBe(fp1);
    expect(outboundAttemptFingerprint({ selectedSender: "larkcli:user", text: "hi" })).not.toBe(fp1);
    expect(outboundAttemptFingerprint({ selectedSender: "larkcli:bot", text: "hi!" })).not.toBe(fp1);

    // Error classification for fresh client_id vs ambiguous retry & invalidation
    const invalidErr = new ApiError(400, "invalid sender", { code: "invalid_sender_selection", delivered: "none" });
    const refusedErr = new ApiError(502, "refused", { code: "outbound_send_refused", delivered: "none" });
    const doubtErr = new ApiError(502, "in doubt", { code: "assistant_in_doubt", delivered: "unknown" });
    expect(isConfirmedUndeliveredError(invalidErr)).toBe(true);
    expect(isConfirmedUndeliveredError(refusedErr)).toBe(true);
    expect(isConfirmedUndeliveredError(doubtErr)).toBe(false);
    expect(isConfirmedUndeliveredError(new TypeError("Failed to fetch"))).toBe(false);
    expect(shouldInvalidateMessagingSenders(invalidErr)).toBe(true);
    expect(shouldInvalidateMessagingSenders(refusedErr)).toBe(true);
    expect(shouldInvalidateMessagingSenders(doubtErr)).toBe(false);
  });
});
