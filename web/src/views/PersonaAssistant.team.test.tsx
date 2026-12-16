// @vitest-environment jsdom
// Team mode (docs/assistant/team-mode.md): the Persona tab opens the front on its own computer, and the main
// conversation stays reachable by its own address as the execution layer.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { setToken } from "../lib/api";
import { resetManagerChoice } from "../lib/manager-choice";
import { getState, reset } from "../lib/store";
import { conversationHome, PersonaAssistant } from "./PersonaAssistant";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.hoisted(() => {
  Object.assign(globalThis, {
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    ResizeObserver: class { observe() {} unobserve() {} disconnect() {} },
    IntersectionObserver: class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } },
  });
});
vi.mock("./chat/ChatView", () => ({
  ChatView: (p: { mid: string; sid: string }) => <div data-chat={`${p.mid}/${p.sid}`} />,
}));
vi.mock("./assistant/Readiness", () => ({
  useReadinessGate: () => ({ readiness: null }), ReadinessCard: () => null, ChatOnlyNote: () => null, FailureCard: () => null,
}));
let host: HTMLDivElement;
let root: Root;
const render = (sid?: string) => act(() => root.render(<PersonaAssistant sid={sid} onToggleSidebar={() => {}} />));
beforeEach(() => {
  localStorage.clear();
  resetManagerChoice();
  reset();
  setToken("test-credential");
  vi.stubGlobal("fetch", vi.fn(() => new Promise(() => {})));
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); reset(); resetManagerChoice(); vi.unstubAllGlobals(); });

const team = { machine_id: "hub", main: "main", main_machine_id: "box", main_mode: "team", main_front: "team-front", main_front_machine_id: "hub", conversations: [] };

it("opens the main conversation in single agent mode", () => {
  Object.assign(getState(), { assistant: { ...team, main_mode: "single_agent" } });
  render();
  expect(host.querySelector('[data-chat="box/main"]')).not.toBeNull();
});

it("opens the front in team mode, and the main conversation by its own address", () => {
  Object.assign(getState(), { assistant: team });
  render();
  expect(host.querySelector('[data-chat="hub/team-front"]')).not.toBeNull();
  render("main");
  expect(host.querySelector('[data-chat="box/main"]')).not.toBeNull();
  render("team-front");
  expect(host.querySelector('[data-chat="hub/team-front"]')).not.toBeNull();
});

it("goes back to the main conversation when the mode is switched back", () => {
  Object.assign(getState(), { assistant: team });
  render();
  Object.assign(getState(), { assistant: { ...team, main_mode: "single_agent" } });
  render();
  expect(host.querySelector('[data-chat="box/main"]')).not.toBeNull();
});

it("counts the front as the assistant's own conversation", () => {
  expect(conversationHome("team-front", "", { ...team } as never, {})).toBeNull();
});
