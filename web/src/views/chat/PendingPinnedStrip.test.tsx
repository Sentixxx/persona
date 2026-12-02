// @vitest-environment jsdom
// "Pending (N) · Pinned (M)": one line that opens a list to jump to each card and open each pin.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const opened = vi.hoisted(() => [] as string[]);
vi.mock("../../lib/handoff", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/handoff")>()),
  openAgent: (mid: string, sid: string) => opened.push(`${mid}/${sid}`),
}));
import { PendingPinnedStrip } from "./PendingPinnedStrip";
import { t } from "../../i18n";
import { getState } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ix = (id: string, question: string, created_at: string, over: Partial<Interaction> = {}) => ({
  id, machine_id: "m", session_id: "s", kind: "question", tool_name: "AskUserQuestion", created_at,
  questions: [{ question, options: [{ label: "Yes" }, { label: "No" }] }], ...over,
} as Interaction);
const pending = [ix("a", "Ship it now?", "2026-01-01T00:00:00Z"), ix("b", "Use the new parser?", "2026-01-01T00:03:00Z", { kind: "permission", questions: undefined, tool_name: "Bash", tool_input: { command: "ls" } })];
const pinned = [{ machine_id: "m", session_id: "p1", title: "Docs worker" } as Session];

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  opened.length = 0;
  Object.assign(getState(), { sessions: { m: [{ machine_id: "m", session_id: "s" } as Session] }, interactions: pending, answered: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PendingPinnedStrip", () => {
  it("summarises in one line and opens a list on tap", async () => {
    const jump = vi.fn();
    await act(async () => root.render(<PendingPinnedStrip pending={pending} pinned={pinned} narrow={false} keyboard={false} onJump={jump} />));
    const head = host.querySelector<HTMLButtonElement>("[data-pending-strip] > button")!;
    expect(head.textContent).toContain(`${t("chat-pendingstrip.pending", { count: 2 })} · ${t("chat-pendingstrip.pinned", { count: 1 })}`);
    expect(head.getAttribute("aria-expanded")).toBe("false");
    await act(async () => head.click());
    expect(head.getAttribute("aria-expanded")).toBe("true");
    // the suggestion has its options right there; the permission only jumps
    expect(host.querySelectorAll("[data-inline-choices]")).toHaveLength(1);
    const jumpA = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-pendingstrip.jump", { line: "Ship it now?" })}"]`)!;
    await act(async () => jumpA.click());
    expect(jump).toHaveBeenCalledWith(pending[0]);
    const pin = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-pendingstrip.open_pin", { name: "Docs worker" })}"]`)!;
    await act(async () => pin.click());
    expect(opened).toEqual(["m/p1"]);
  });

  it("draws nothing for a single card and no pins", async () => {
    await act(async () => root.render(<PendingPinnedStrip pending={pending.slice(0, 1)} pinned={[]} narrow={false} keyboard={false} onJump={() => {}} />));
    expect(host.querySelector("[data-pending-strip]")).toBeNull();
  });
});
