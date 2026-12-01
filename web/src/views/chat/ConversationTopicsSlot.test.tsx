// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const mocks = vi.hoisted(() => {
  const listeners = new Set<() => void>();
  const state = { features: [] as string[] };
  return {
    state,
    fetchConversationTopics: vi.fn(),
    setFeatures(next: string[]) {
      state.features = next;
      listeners.forEach((l) => l());
    },
    subscribe(l: () => void) {
      listeners.add(l);
      return () => { listeners.delete(l); };
    },
  };
});

vi.mock("../../lib/store", () => ({
  hubHas: (features: string[], feature: string) => features.includes(feature),
  onHubEvent: () => () => {},
  useStore: <T,>(sel: (s: typeof mocks.state) => T): T => {
    const [, bump] = (globalThis as unknown as { __reactUseState?: typeof import("react").useState }).__reactUseState?.(0) ?? [0, () => {}];
    void bump;
    return sel(mocks.state);
  },
}));

vi.mock("../../lib/conversation-topics", async (orig) => {
  const actual = await orig<typeof import("../../lib/conversation-topics")>();
  return {
    ...actual,
    fetchConversationTopics: mocks.fetchConversationTopics,
  };
});

import { ConversationTopicsSlot } from "./ConversationTopicsSlot";

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  mocks.state.features = [];
  mocks.fetchConversationTopics.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

async function flush() {
  await act(async () => {
    for (let i = 0; i < 10; i++) await Promise.resolve();
  });
}

describe("ConversationTopicsSlot", () => {
  it("stays completely absent and makes no request when the hub does not advertise conversation_topics", async () => {
    mocks.state.features = ["sessions_list"];
    await act(async () => {
      root.render(
        <ConversationTopicsSlot
          sid="chat-1"
          mid="m1"
          onJumpToItem={vi.fn()}
          onOpenTodo={vi.fn()}
        />,
      );
    });
    await flush();
    expect(host.innerHTML).toBe("");
    expect(mocks.fetchConversationTopics).not.toHaveBeenCalled();
  });

  it("loads the bar once conversation_topics is advertised and falls back to unavailable if the feature drops", async () => {
    mocks.state.features = ["conversation_topics"];
    mocks.fetchConversationTopics.mockResolvedValue({
      capability: "available",
      board: {
        logical_conversation_id: "chat-1",
        goal: "Review quarterly goals",
        version: 1,
        freshness: "fresh",
        persistent: false,
        updated_at: "2026-11-30T10:00:00Z",
        counts: { needs_action: 1, handed_off: 0, resolved: 0, total: 1 },
        topics: [
          {
            id: "t1",
            title: "Confirm milestones",
            status: "needs_action",
            source_state: "unknown",
            user_override: false,
            updated_at: "2026-11-30T10:00:00Z",
          },
        ],
      },
    });
    await act(async () => {
      root.render(
        <ConversationTopicsSlot
          sid="chat-1"
          mid="m1"
          onJumpToItem={vi.fn()}
          onOpenTodo={vi.fn()}
        />,
      );
    });
    await act(async () => { await import("./ConversationTopicsBar"); });
    await flush();
    expect(host.querySelector('[data-conversation-topics-bar="ready"]')).not.toBeNull();

    // Rolling upgrade: feature disappears from hello.features
    mocks.state.features = ["sessions_list"];
    await act(async () => {
      root.render(
        <ConversationTopicsSlot
          sid="chat-1"
          mid="m1"
          onJumpToItem={vi.fn()}
          onOpenTodo={vi.fn()}
        />,
      );
    });
    await flush();
    const unavailable = host.querySelector('[data-conversation-topics-bar="unavailable"]');
    expect(unavailable).not.toBeNull();
    expect(unavailable?.textContent).not.toMatch(/\b0\b/);
  });
});
