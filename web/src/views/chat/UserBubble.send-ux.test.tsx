// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { OutboxEntry } from "../../lib/outbox";
import type { Session } from "../../lib/types";
import { ChatActionsContext, type ChatActions } from "./chat-actions";

const fake = vi.hoisted(() => ({
  row: { machine_id: "m", session_id: "s", status: "idle", state: "idle", state_since: "2026-11-30T10:00:00Z" } as Session,
  events: new Map<string, (e: Record<string, unknown>) => void>(),
  listeners: [] as (() => void)[],
}));

vi.mock("../../lib/store", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...actual,
    getSession: () => fake.row,
    onHubEvent: (name: string, f: (e: Record<string, unknown>) => void) => fake.events.set(name, f),
    subscribe: (f: () => void) => {
      fake.listeners.push(f);
      return () => {
        const i = fake.listeners.indexOf(f);
        if (i >= 0) fake.listeners.splice(i, 1);
      };
    },
    send: vi.fn(),
  };
});

import { beginMessageSend, configureMessageFeedback, receiveMessageSend, resetMessageFeedback } from "../../lib/message-send";
import { UserBubble } from "./SegmentView";
import { OutboxBubbles } from "./OutboxBubbles";
import { UndeliveredBubble } from "./UndeliveredBubbles";

configureMessageFeedback({
  getSession: () => fake.row,
  onHubEvent: (name, f) => fake.events.set(name, f),
  send: vi.fn(),
  subscribe: (f) => fake.listeners.push(f),
  receiptsAllowed: () => true,
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const chatActions: ChatActions = {
  draftKey: "m/s",
  title: "Chat",
  canCompose: true,
  speaker: "Persona",
  images: () => [],
};

describe("UserBubble and OutboxBubbles send UX", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    vi.useFakeTimers();
    resetMessageFeedback();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    resetMessageFeedback();
    vi.useRealTimers();
  });

  it("keeps online sending bubbles solid, preserves DOM identity across pending->sent, and delays outer clock by 500ms", () => {
    const id = "client-1";
    const msg = { id: `pending:${id}`, client_msg_id: id, text: "Hello across platforms", images: [], contexts: [], ts: "2026-11-30T10:00:00Z" };
    beginMessageSend("m", "s", id, msg.text);

    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chatActions}>
          <UserBubble msg={msg} mid="m" sid="s" pending sendState="sending" gutterState="sending" />
        </ChatActionsContext.Provider>,
      );
    });

    const hitTarget = host.querySelector("[data-hit-target]");
    expect(hitTarget?.className).not.toContain("opacity-60");
    const firstTextNode = host.querySelector("[data-bubble-text]");
    expect(firstTextNode).not.toBeNull();
    // 0..499ms: outer clock stays hidden
    expect(host.querySelector('[data-send-gutter="sending"]')).toBeNull();
    act(() => { vi.advanceTimersByTime(499); });
    expect(host.querySelector('[data-send-gutter="sending"]')).toBeNull();
    // 500ms+: slow-network clock appears in the outer gutter
    act(() => { vi.advanceTimersByTime(1); });
    expect(host.querySelector('[data-send-gutter="sending"]')).not.toBeNull();

    // Hub processing receipt clears the outer sending clock immediately
    act(() => {
      receiveMessageSend({
        type: "message_send_state",
        machine_id: "m",
        session_id: "s",
        client_msg_id: id,
        state: "processing",
        at: "2026-11-30T10:00:01.000000001Z",
      });
    });
    expect(host.querySelector('[data-send-gutter="sending"]')).toBeNull();

    // Flipping pending -> sent keeps MessageActions mounted and never remounts [data-bubble-text]
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chatActions}>
          <UserBubble msg={msg} mid="m" sid="s" pending={false} sendState="sent" />
        </ChatActionsContext.Provider>,
      );
    });
    expect(host.querySelector("[data-bubble-text]")).toBe(firstTextNode);
    expect(host.querySelector("[data-hit-target]")?.className).not.toContain("opacity-60");
  });

  it("dims offline waiting, failed, and in-doubt OutboxBubbles immediately at 0ms with outer gutter marks", () => {
    const entries: OutboxEntry[] = [
      { id: "e-wait", text: "Waiting offline", images: [], at: 1, state: "sending" },
      { id: "e-fail", text: "Refused message", images: [], at: 2, state: "failed", error: "refused" },
      { id: "e-doubt", text: "Uncertain delivery", images: [], at: 3, state: "failed", inDoubt: true, error: "lost" },
    ];
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chatActions}>
          <OutboxBubbles mid="m" sid="s" entries={entries} online={false} />
        </ChatActionsContext.Provider>,
      );
    });

    const waitBubble = host.querySelector('[data-outbox="e-wait"] [data-hit-target]');
    const failBubble = host.querySelector('[data-outbox="e-fail"] [data-hit-target]');
    const doubtBubble = host.querySelector('[data-outbox="e-doubt"] [data-hit-target]');
    expect(waitBubble?.className).toContain("opacity-60");
    expect(failBubble?.className).toContain("opacity-60");
    expect(doubtBubble?.className).toContain("opacity-60");

    expect(host.querySelector('[data-outbox="e-wait"] [data-send-gutter="waiting"]')).not.toBeNull();
    expect(host.querySelector('[data-outbox="e-fail"] [data-send-gutter="failed"]')).not.toBeNull();
    expect(host.querySelector('[data-outbox="e-doubt"] [data-send-gutter="inDoubt"]')).not.toBeNull();
  });

  it("dims online waiting pending bubbles and shows the waiting gutter mark at 0ms", () => {
    const id = "client-waits";
    const msg = { id: `pending:${id}`, client_msg_id: id, text: "Queued after ultracode", images: [], contexts: [], ts: "2026-11-30T10:00:00Z" };
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chatActions}>
          <UserBubble msg={msg} mid="m" sid="s" pending sendState="sending" dimmed gutterState="waiting" />
        </ChatActionsContext.Provider>,
      );
    });

    expect(host.querySelector("[data-hit-target]")?.className).toContain("opacity-60");
    expect(host.querySelector('[data-send-gutter="waiting"]')).not.toBeNull();
    expect(host.querySelector('[data-send-gutter="sending"]')).toBeNull();
  });

  it("renders UndeliveredBubble dimmed with outer inDoubt and failed gutter marks", () => {
    act(() => {
      root.render(
        <ChatActionsContext.Provider value={chatActions}>
          <UndeliveredBubble
            mid="m"
            sid="s"
            m={{ id: "u-wait", text: "Held on server", at: "2026-11-30T10:00:00Z", state: "waiting", error: "computer offline" }}
          />
          <UndeliveredBubble
            mid="m"
            sid="s"
            m={{ id: "u-fail", text: "Failed on server", at: "2026-11-30T10:01:00Z", state: "failed", error: "rejected" }}
          />
        </ChatActionsContext.Provider>,
      );
    });

    expect(host.querySelector('[data-undelivered="u-wait"] [data-hit-target]')?.className).toContain("opacity-60");
    expect(host.querySelector('[data-undelivered="u-wait"] [data-send-gutter="inDoubt"]')).not.toBeNull();
    expect(host.querySelector('[data-undelivered="u-fail"] [data-hit-target]')?.className).toContain("opacity-60");
    expect(host.querySelector('[data-undelivered="u-fail"] [data-send-gutter="failed"]')).not.toBeNull();
  });
});
