// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, expect, it, vi } from "vitest";
import type { SessionLive } from "../../lib/types";
import { WaitPhaseLine, waitPhaseWords } from "./WaitPhaseLine";
import { WaitPhaseSlot } from "./WaitPhaseSlot";

// what the hub pushed last for the conversation (lib/live.ts's useSessionLive, as WorkGroup.timeline.test.tsx does)
const pushed = vi.hoisted(() => ({ live: null as SessionLive | null }));
vi.mock("../../lib/live", async (load) => ({ ...(await load<typeof import("../../lib/live")>()), useSessionLive: () => pushed.live }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => {
  pushed.live = null;
});

const words = (live: SessionLive | null) => waitPhaseWords(live)?.text ?? null;

it("says each step in the assistant's own voice (zh-Hans)", () => {
  expect(words({ phase: "starting", cold: true })).toBe("来了，我看一眼");
  expect(words({ phase: "loading", cold: true })).toBe("先把今天的事过一遍");
  expect(words({ phase: "waiting" })).toBe("在看你说的");
  expect(words({ phase: "thinking", thinking: true })).toBe("想一想怎么说");
});

it("takes the count from the snapshot's facts, never a fixed number", () => {
  expect(words({ phase: "loading", facts: { waiting_on_owner: 2 } })).toBe("先把今天的事过一遍 · 有 2 件在等你");
  expect(words({ phase: "loading", facts: { waiting_on_owner: 7 } })).toBe("先把今天的事过一遍 · 有 7 件在等你");
  expect(words({ phase: "loading", facts: { waiting_on_owner: 0 } })).toBe("先把今天的事过一遍");
});

it("says a slow wait plainly with how long it really waited, and a retry before that", () => {
  expect(words({ phase: "loading", slow: true, elapsed_s: 32 })).toMatch(/^今天有点慢，我还在，不用重发 · 32/);
  expect(words({ phase: "waiting", slow: true })).toBe("今天有点慢，我还在，不用重发");
  expect(words({ phase: "waiting", slow: true, retry_attempt: 2, retry_max: 10 })).toBe("刚才没连上，再试一次");
  // once it thinks, it is no longer waiting: neither slow nor retry speak over it
  expect(words({ phase: "thinking", slow: true, retry_attempt: 2 })).toBe("想一想怎么说");
});

it("clears: no phase (an Agents status line) and replying say nothing", () => {
  expect(waitPhaseWords(null)).toBeNull();
  expect(waitPhaseWords({ verb: "Frosting", elapsed_s: 3 })).toBeNull();
  expect(waitPhaseWords({ phase: "replying" })).toBeNull();
  expect(renderToStaticMarkup(<WaitPhaseLine live={{ phase: "replying" }} />)).toBe("");
});

it("marks each step and drops the shimmer when slow", () => {
  const html = (live: SessionLive) => renderToStaticMarkup(<WaitPhaseLine live={live} />);
  expect(html({ phase: "thinking" })).toContain('data-wait-mark="thinking"');
  expect(html({ phase: "starting" })).toContain('data-wait-phase="starting"');
  const slow = html({ phase: "waiting", slow: true });
  expect(slow).toContain('data-wait-phase="slow"');
  expect(slow).not.toContain("bg-clip-text");
  expect(html({ phase: "waiting" })).toContain("bg-clip-text");
});

it("follows the pushes: a step change re-keys the words, replying and null clear the line", async () => {
  const host = document.createElement("div");
  const root = createRoot(host);
  const draw = (live: SessionLive | null) => act(async () => {
    pushed.live = live;
    root.render(<WaitPhaseSlot mid="m" sid="s" fallback={<span data-fallback>处理中…</span>} />);
    await import("./WaitPhaseLine"); // the lazy line has loaded before the assertions
    await new Promise((r) => setTimeout(r, 0)); // and React.lazy has settled
  });
  const phase = () => host.querySelector("[data-wait-phase]")?.getAttribute("data-wait-phase") ?? null;
  try {
    await draw(null);
    expect(host.querySelector("[data-fallback]")).not.toBeNull();
    await draw({ phase: "starting", cold: true });
    expect(phase()).toBe("starting");
    const first = host.querySelector("[data-wait-phase] > span:last-child");
    await draw({ phase: "loading", cold: true, facts: { waiting_on_owner: 2 } });
    expect(host.textContent).toContain("有 2 件在等你");
    expect(host.querySelector("[data-wait-phase] > span:last-child")).not.toBe(first); // re-keyed: its words fade up
    const loading = host.querySelector("[data-wait-phase] > span:last-child");
    await draw({ phase: "loading", cold: true, facts: { waiting_on_owner: 2 }, elapsed_s: 3 });
    expect(host.querySelector("[data-wait-phase] > span:last-child")).toBe(loading); // same step: nothing moves
    await draw({ phase: "replying" });
    expect(phase()).toBeNull();
    await draw({ phase: "waiting" });
    expect(phase()).toBe("waiting");
    await draw(null);
    expect(phase()).toBeNull();
    expect(host.querySelector("[data-fallback]")).not.toBeNull();
  } finally {
    act(() => root.unmount());
  }
});
