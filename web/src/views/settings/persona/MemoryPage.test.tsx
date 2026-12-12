// @vitest-environment jsdom
import { act, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { api, setToken } from "../../../lib/api";
import { MemoryPage } from "./MemoryPage";
import type { AssistantState } from "./types";

vi.mock("../Skills", () => ({ SkillsGroup: () => null }));

function Page() {
  const [info, setInfo] = useState<AssistantState | null>({
    manager: "assistant", memory_dreaming: false, memory_extension_standing_bytes: 4096,
  });
  return <MemoryPage manager="assistant" owner="owner" info={info} scopedApi={api} setInfo={setInfo} />;
}

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

async function flush(times = 10) {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
}

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  setToken("synthetic-credential");
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setToken("");
});

describe("MemoryPage", () => {
  it("guards concurrent saves, rejects mismatched manager replies and ignores late failures after unmount", async () => {
    const puts: Array<Record<string, unknown>> = [];
    let resolveDreaming!: (res: Response) => void;
    let replyManager = "other-manager";

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url.includes("/assistant/memory?view=cards")) return json({ files: [] });
      if (url.endsWith("/assistant") && method === "PUT") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        puts.push(body);
        if ("memory_dreaming" in body) {
          return new Promise<Response>((resolve) => { resolveDreaming = resolve; });
        }
        return json({ manager: replyManager, ...body });
      }
      return json({});
    }));

    await act(async () => root.render(<Page />));
    await flush();

    const standing = host.querySelector<HTMLSelectElement>('[data-settings-group="standing-memory"] select')!;
    const change = () => {
      standing.value = "8192";
      standing.dispatchEvent(new Event("change", { bubbles: true }));
    };
    await act(async () => { change(); change(); });
    await flush();
    expect(puts).toEqual([{ memory_extension_standing_bytes: 8192 }]);
    expect(standing.value).toBe("4096");

    replyManager = "assistant";
    await act(async () => change());
    await flush();
    expect(standing.value).toBe("8192");

    const dreamSwitch = host.querySelector<HTMLButtonElement>('[data-settings-group="memory-dreaming"] [role="switch"]')!;
    await act(async () => {
      dreamSwitch.click();
      dreamSwitch.click();
    });
    expect(puts.filter((p) => "memory_dreaming" in p)).toHaveLength(1);

    await act(async () => root.unmount());
    await act(async () => {
      resolveDreaming(json({ error: "late failure" }, 500));
      await Promise.resolve();
    });
  });

  it("surfaces memory refresh errors over cached entries and passes live refreshed entries to MemoryDialog", async () => {
    let memoryCall = 0;
    let failNextMemoryLoad = false;
    let serverBody = "**Initial body**";
    let serverRevision = "rev-1";

    vi.stubGlobal("fetch", vi.fn<typeof globalThis.fetch>(async (input, init) => {
      const url = String(input);
      const method = init?.method ?? "GET";
      if (url.includes("/assistant/memory?view=cards")) {
        memoryCall += 1;
        if (failNextMemoryLoad) return json({ error: "memory refresh boom" }, 500);
        return json({
          files: [{
            name: "note.md",
            content: "",
            card: { title: "Work note", category: "project", body: serverBody, revision: serverRevision, edit_metadata: true },
          }],
        });
      }
      if (url.includes("/assistant/memory/note.md") && method === "PATCH") {
        // Simulate a 409 conflict while the server now has rev-2.
        serverBody = "**Refreshed body from server**";
        serverRevision = "rev-2";
        return json({ error: "revision conflict" }, 409);
      }
      if (url.endsWith("/assistant")) {
        return json({ manager: "assistant", notes: "" });
      }
      return json({});
    }));

    await act(async () => root.render(<Page />));
    await flush();

    // Open the memory dialog, edit, hit 409 (which triggers loadMemory -> rev-2), then cancel to inspect fresh entry.
    const rowBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.includes("Work note"))!;
    await act(async () => rowBtn.click());
    await flush();

    const dialogBtn = (label: string) =>
      [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].find((b) => b.textContent?.trim() === label)!;
    await act(async () => dialogBtn("Edit").click());
    const textarea = document.querySelector<HTMLTextAreaElement>('[role="dialog"] textarea')!;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      setter.call(textarea, "My conflicting edit");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => dialogBtn("Save").click());
    await flush();
    expect(memoryCall).toBe(2);

    await act(async () => dialogBtn("Cancel").click());
    await flush();
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("**Refreshed body from server**");

    // Next refresh fails while cached entries remain: error must be surfaced with Retry, and Retry clears it.
    failNextMemoryLoad = true;
    await act(async () => dialogBtn("Edit").click());
    const ta2 = document.querySelector<HTMLTextAreaElement>('[role="dialog"] textarea')!;
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      setter.call(ta2, "Another edit");
      ta2.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => dialogBtn("Save").click());
    await flush();
    // Close dialog to inspect memory card group error banner.
    const closeBtn = document.querySelector<HTMLButtonElement>('[role="dialog"] button[aria-label="Close"]') ?? dialogBtn("Cancel");
    await act(async () => closeBtn.click());
    await flush();

    expect(host.textContent).toContain("memory refresh boom");
    expect(host.textContent).toContain("Work note");

    failNextMemoryLoad = false;
    const retryBtn = [...host.querySelectorAll<HTMLButtonElement>('[data-settings-group="knows"] button')].find((b) => b.textContent?.includes("Retry"))!;
    await act(async () => retryBtn.click());
    await flush();
    expect(host.textContent).not.toContain("memory refresh boom");
  });
});
