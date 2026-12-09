// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import type { Interaction, Session } from "../../lib/types";

let liveInteractions: Interaction[] = [];
let liveSessions: Record<string, Session[]> = {};

vi.mock("../../lib/store", () => ({
  useStore: (sel: (s: { interactions: Interaction[]; sessions: Record<string, Session[]> }) => unknown) =>
    sel({ interactions: liveInteractions, sessions: liveSessions }),
}));

vi.mock("../chat/Interactions", () => ({
  InteractionCard: ({ ix }: { ix: Interaction }) => (
    <div data-testid="mock-interaction-card" data-ix={ix.id}>
      {ix.summary || ix.id}
    </div>
  ),
}));

import EscalatedAskLine from "./EscalatedAskLine";

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  liveInteractions = [];
  liveSessions = {};
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const feedItem = (body: Record<string, unknown>): FeedItem => ({
  id: "esc_work_1",
  conversation: "main",
  at: "2026-12-09T04:09:38Z",
  kind: "escalated_ask",
  ref: "work_1",
  body,
});

describe("EscalatedAskLine", () => {
  it("renders the live InteractionCard inline while pending", () => {
    liveInteractions = [
      {
        id: "work_1",
        machine_id: "devbox",
        session_id: "agy-t1rk",
        kind: "question",
        summary: "Choose next batch",
        created_at: "2026-12-09T04:08:44Z",
      },
    ];
    act(() => {
      root.render(
        <EscalatedAskLine
          item={feedItem({
            interaction_id: "work_1",
            machine_id: "devbox",
            session_id: "agy-t1rk",
            session_title: "Summarize Lark Document",
            state: "pending",
          })}
        />,
      );
    });
    const card = host.querySelector("[data-testid='mock-interaction-card']");
    expect(card?.getAttribute("data-ix")).toBe("work_1");
  });

  it("renders a read-only chosen receipt once resolved", () => {
    act(() => {
      root.render(
        <EscalatedAskLine
          item={feedItem({
            interaction_id: "work_1",
            machine_id: "devbox",
            session_id: "agy-t1rk",
            session_title: "Summarize Lark Document",
            question: "Which batch first?",
            state: "resolved",
            answer: "先清两仓「直接改」项",
          })}
        />,
      );
    });
    const receipt = host.querySelector("[data-testid='escalated-ask-receipt']");
    expect(receipt?.getAttribute("data-state")).toBe("resolved");
    expect(receipt?.textContent).toContain("Summarize Lark Document");
    expect(receipt?.textContent).toContain("先清两仓「直接改」项");
  });

  it("renders a read-only withdrawn receipt when continued in the original session", () => {
    act(() => {
      root.render(
        <EscalatedAskLine
          item={feedItem({
            interaction_id: "work_1",
            machine_id: "devbox",
            session_id: "agy-t1rk",
            session_title: "Summarize Lark Document",
            state: "withdrawn",
          })}
        />,
      );
    });
    const receipt = host.querySelector("[data-testid='escalated-ask-receipt']");
    expect(receipt?.getAttribute("data-state")).toBe("withdrawn");
    expect(receipt?.textContent).toContain("Summarize Lark Document");
  });

  it("reactively reflects child session completion when the issue was fixed in the child session", () => {
    liveSessions = {
      devbox: [
        {
          machine_id: "devbox",
          session_id: "agy-t1rk",
          title: "Summarize Lark Document",
          cwd: "/wksp",
          state: "idle",
          status: "done",
          work: { phase: "done", line: "两仓 MR 已创建回读，清单全部完成" },
        },
      ],
    };
    act(() => {
      root.render(
        <EscalatedAskLine
          item={feedItem({
            interaction_id: "work_1",
            machine_id: "devbox",
            session_id: "agy-t1rk",
            session_title: "Summarize Lark Document",
            state: "withdrawn",
          })}
        />,
      );
    });
    const receipt = host.querySelector("[data-testid='escalated-ask-receipt']");
    expect(receipt?.textContent).toContain("两仓 MR 已创建回读，清单全部完成");
  });
});
