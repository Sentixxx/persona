// @vitest-environment jsdom
// A peer's second message in a run draws no header of its own; another agent's run starts after a separator.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { PeerMessage } from "./Messages";
import { MessageGroupContext } from "./message-group-context";
import { t } from "../../i18n";
import type { UserMessage } from "../../lib/turns";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const msg = (id: string, from: string): UserMessage => ({ id, text: `words of ${id}`, images: [], contexts: [], from });

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PeerMessage in a group", () => {
  it("hides a continued message's header and draws a separator before a new agent", async () => {
    const marks = new Map([["b", { continued: true, separator: false }], ["c", { continued: false, separator: true }]]);
    await act(async () => root.render(
      <MessageGroupContext.Provider value={marks}>
        <PeerMessage msg={msg("a", "parser")} />
        <PeerMessage msg={msg("b", "parser")} />
        <PeerMessage msg={msg("c", "docs")} />
      </MessageGroupContext.Provider>,
    ));
    const header = (name: string) => t("chat-messages.from", { name });
    expect(host.textContent?.split(header("parser")).length).toBe(2); // one header for the run
    expect(host.textContent).toContain(header("docs"));
    expect(host.querySelector("[data-group=continued]")?.getAttribute("aria-label")).toBe(header("parser"));
    expect(host.querySelectorAll("hr[data-group-separator]")).toHaveLength(1);
    expect(host.textContent).toContain("words of b");
  });

  it("keeps every header without marks", async () => {
    await act(async () => root.render(<><PeerMessage msg={msg("a", "parser")} /><PeerMessage msg={msg("b", "parser")} /></>));
    expect(host.textContent?.split(t("chat-messages.from", { name: "parser" })).length).toBe(3);
  });
});
