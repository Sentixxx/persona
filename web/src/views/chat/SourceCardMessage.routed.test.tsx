// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { SourceCardMessage } from "./SourceCardMessage";
import { endInteraction, getState, reset, upsertSession } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import type { UserMessage } from "../../lib/turns";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ROUTED_TEXT = [
  "请审核这张内部卡片（agent_question）。",
  "interaction_id=work_esc_1 kind=question machine=local session_id=agy-worker-1 tool=persona_triage",
  "- 需要我现在部署到本机 persona-core 吗？（选项：现在部署 / 先不部署）",
  "下级主管升级说明（来自 sub-mgr）：需要你确认是否立即部署。",
].join("\n");

const MSG: UserMessage = {
  id: "msg-routed-1",
  text: ROUTED_TEXT,
  images: [],
  contexts: [],
  source: { kind: "relay", conversation_id: "sub-mgr" },
};

const BASE_IX: Interaction = {
  id: "work_esc_1",
  machine_id: "local",
  session_id: "agy-worker-1",
  session_title: "Persona Bug AskUserQuestion Options Issue",
  kind: "question",
  tool_name: "persona_triage",
  questions: [
    {
      question: "需要我现在部署到本机 persona-core 吗？",
      options: [{ label: "现在部署" }, { label: "先不部署" }],
    },
  ],
  delegate: {
    reason: "涉及本机线上服务重部署与重启",
    recommend: "现在部署",
  },
  escalation_chain: [
    { from: "sub-mgr", to: "main", reason: "升级审批", recommend: "现在部署" },
    { from: "main", to: "owner", reason: "涉及本机线上服务重部署与重启", recommend: "现在部署" },
  ],
};

let container: HTMLDivElement;
let root: Root;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
  upsertSession({
    machine_id: "local",
    session_id: "agy-worker-1",
    title: "Persona Bug AskUserQuestion Options Issue",
    cwd: "/repo",
    status: "idle",
    state: "needs_you",
    updated_at: "2026-12-08T10:00:00Z",
    capabilities: { send: true, approve: true },
  } as Session);
  Object.assign(getState(), {
    interactions: [],
    machines: [{ id: "local", name: "local", online: true }],
    todos: [],
  });
});

afterEach(() => {
  act(() => {
    root.unmount();
  });
  container.remove();
  reset();
});

describe("RoutedCardView live shared Ask state", () => {
  it("renders live interactive Ask options when escalated card is handed to owner and removes them when resolved", () => {
    Object.assign(getState(), { interactions: [{ ...BASE_IX, delegating: false }] });
    act(() => {
      root.render(<SourceCardMessage msg={MSG} mid="local" text={ROUTED_TEXT} fallback={null} />);
    });

    expect(container.querySelector('[data-card="work_esc_1"]')).not.toBeNull();
    expect(container.textContent).toContain("现在部署");
    expect(container.textContent).toContain("先不部署");

    // Simulate resolved signal (answered in Needs you, worker chat, or locally on machine).
    act(() => {
      endInteraction("work_esc_1");
    });

    expect(container.querySelector('[data-card="work_esc_1"]')).toBeNull();
  });

  it("keeps escalated card non-interactive while still delegating to a supervisor tier", () => {
    Object.assign(getState(), { interactions: [{ ...BASE_IX, delegating: true, escalated_to: "main" }] });
    act(() => {
      root.render(<SourceCardMessage msg={MSG} mid="local" text={ROUTED_TEXT} fallback={null} />);
    });

    expect(container.querySelector('[data-card="work_esc_1"]')).toBeNull();
  });
});
