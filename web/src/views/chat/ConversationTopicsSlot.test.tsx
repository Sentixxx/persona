// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { conversationTopicsBarShown, setConversationTopicsBarShown } from "../../lib/conversation-topics-bar";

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

const readyBoardResponse = {
  capability: "available" as const,
  board: {
    logical_conversation_id: "chat-1",
    goal: "Review quarterly goals",
    version: 1,
    freshness: "fresh" as const,
    persistent: false,
    updated_at: "2026-11-30T10:00:00Z",
    counts: { needs_action: 1, handed_off: 0, resolved: 0, total: 1 },
    topics: [
      {
        id: "t1",
        title: "Confirm milestones",
        status: "needs_action" as const,
        source_state: "unknown" as const,
        user_override: false,
        updated_at: "2026-11-30T10:00:00Z",
      },
    ],
  },
};

beforeEach(async () => {
  await initI18n("en");
  localStorage.clear();
  setConversationTopicsBarShown(true);
  mocks.state.features = [];
  mocks.fetchConversationTopics.mockReset();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  setConversationTopicsBarShown(true);
});

async function flush() {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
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

  it("defaults to shown, hides immediately via the Hide button, persists false, and skips /topics fetches when hidden", async () => {
    expect(conversationTopicsBarShown()).toBe(true);
    expect(localStorage.getItem("persona.conversation-topics-bar")).toBeNull();

    // Non-false / invalid localStorage values also fall back to shown (true).
    localStorage.setItem("persona.conversation-topics-bar", "invalid");
    expect(conversationTopicsBarShown()).toBe(true);
    localStorage.removeItem("persona.conversation-topics-bar");

    mocks.state.features = ["conversation_topics"];
    mocks.fetchConversationTopics.mockResolvedValue(readyBoardResponse);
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
    expect(mocks.fetchConversationTopics).toHaveBeenCalledTimes(1);

    const hideBtn = host.querySelector<HTMLButtonElement>('[data-testid="topics-bar-hide"]');
    expect(hideBtn).not.toBeNull();
    expect(hideBtn!.getAttribute("aria-label")).toBe("Hide top conversation topics bar");
    await act(async () => {
      hideBtn!.click();
    });
    await flush();
    expect(conversationTopicsBarShown()).toBe(false);
    expect(localStorage.getItem("persona.conversation-topics-bar")).toBe("false");
    expect(host.innerHTML).toBe("");

    // Remounting while hidden stays unmounted and makes zero /topics requests.
    mocks.fetchConversationTopics.mockClear();
    await act(async () => {
      root.render(
        <ConversationTopicsSlot
          sid="chat-2"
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

  it("reacts to cross-tab storage changes and falls back to unavailable if the feature drops while enabled", async () => {
    mocks.state.features = ["conversation_topics"];
    mocks.fetchConversationTopics.mockResolvedValue(readyBoardResponse);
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

    // Hide from another tab via storage event ("0" and "false" both disable)
    localStorage.setItem("persona.conversation-topics-bar", "0");
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: "persona.conversation-topics-bar" }));
    });
    await flush();
    expect(conversationTopicsBarShown()).toBe(false);
    expect(host.innerHTML).toBe("");

    // Re-enable from another tab via storage event
    localStorage.removeItem("persona.conversation-topics-bar");
    await act(async () => {
      dispatchEvent(new StorageEvent("storage", { key: "persona.conversation-topics-bar" }));
    });
    await flush();
    expect(conversationTopicsBarShown()).toBe(true);
    expect(host.querySelector('[data-conversation-topics-bar="ready"]')).not.toBeNull();

    // Rolling-upgrade feature drop while enabled transitions to unavailable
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

    // Hide button also works in unavailable state
    const hideBtn = host.querySelector<HTMLButtonElement>('[data-testid="topics-bar-hide"]');
    expect(hideBtn).not.toBeNull();
    await act(async () => {
      hideBtn!.click();
    });
    await flush();
    expect(host.innerHTML).toBe("");
    expect(localStorage.getItem("persona.conversation-topics-bar")).toBe("false");
  });
});
