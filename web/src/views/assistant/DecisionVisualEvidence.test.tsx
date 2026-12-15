// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setToken } from "../../lib/api";
import { INLINE_SIZE, REMOTE_IMAGES_FEATURE, remoteImageURL, VIEWER_SIZE } from "../../lib/reply-images";
import { getState } from "../../lib/store";
import type { TodoAsk } from "../../lib/todos";
import { resetSignedURLCache } from "../../lib/url-sign";
import { mockUrlSignFetch } from "../../test/url-sign-fixture";
import { DecisionVisualEvidence } from "./DecisionVisualEvidence";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const blobMock = vi.fn();

vi.mock("../../lib/api", async (importOriginal) => {
  const actual = await importOriginal<typeof import("../../lib/api")>();
  return {
    ...actual,
    apiBlob: (...args: unknown[]) => blobMock(...args),
    credentialOwner: () => "owner-1",
  };
});

const todo = { id: "todo-1", manager: "m1" };

function mount(ask: TodoAsk) {
  const host = document.createElement("div");
  document.body.appendChild(host);
  const root = createRoot(host);
  act(() => {
    root.render(<DecisionVisualEvidence ask={ask} todo={todo} />);
  });
  return { host, root };
}

async function flush() {
  await act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });
}

describe("DecisionVisualEvidence rejected screenshots (#28548)", () => {
  beforeEach(() => {
    blobMock.mockReset();
    URL.createObjectURL = vi.fn(() => "blob:mock-url");
    URL.revokeObjectURL = vi.fn();
  });

  afterEach(() => {
    Object.assign(getState(), { features: [] });
    resetSignedURLCache();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    document.body.innerHTML = "";
  });

  it("signs both preview sizes through the hub and never assigns the external URL to an image", async () => {
    setToken("tok-test");
    Object.assign(getState(), { features: [REMOTE_IMAGES_FEATURE] });
    vi.stubGlobal("fetch", mockUrlSignFetch());
    vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
    const preview_url = "https://images.example.org/chart.png";
    const assigned: string[] = [];
    const setAttribute = HTMLImageElement.prototype.setAttribute;
    vi.spyOn(HTMLImageElement.prototype, "setAttribute").mockImplementation(function (this: HTMLImageElement, name, value) {
      if (name === "src") assigned.push(value);
      setAttribute.call(this, name, value);
    });
    const { host, root } = mount({ asked_at: "2026-01-01T00:00:00Z", visual_evidence: {
      screenshots: [{ preview_url }, { preview_url: "https://images.example.org/rejected.png", unavailable: true }],
    } } as TodoAsk);
    try {
      await act(async () => { await vi.dynamicImportSettled(); });
      await vi.waitFor(async () => {
        await flush();
        expect(host.querySelector("img")?.getAttribute("src")).toBe(`${remoteImageURL(preview_url, INLINE_SIZE)}&sig=v1.test`);
      });
      expect(host.querySelectorAll("img")).toHaveLength(1);
      expect(host.querySelector("[data-external-image]")).toBeNull();
      await act(async () => host.querySelector<HTMLButtonElement>("button")!.click());
      await act(async () => { await vi.dynamicImportSettled(); });
      await vi.waitFor(async () => {
        await flush();
        expect(document.querySelector('[role="dialog"] img')?.getAttribute("src")).toBe(`${remoteImageURL(preview_url, VIEWER_SIZE)}&sig=v1.test`);
      });
      expect(assigned.some((src) => src.startsWith("https://"))).toBe(false);
    } finally {
      act(() => root.unmount());
    }
  });

  it("keeps consent specific to the preview URL, task and decision round", async () => {
    const askFor = (preview_url: string, asked_at = "2026-01-01T00:00:00Z") =>
      ({ asked_at, visual_evidence: { screenshots: [{ preview_url }] } }) as TodoAsk;
    const original = askFor("https://images.example.org/first.png");
    const { host, root } = mount(original);
    try {
      await act(async () => { await vi.dynamicImportSettled(); });
      expect(host.querySelector("img")).toBeNull();
      const allow = () => act(() => host.querySelector<HTMLButtonElement>("[data-external-image]")!.click());
      allow();
      expect(host.querySelector("img")?.src).toBe("https://images.example.org/first.png");
      const next = askFor("https://images.example.org/second.png");
      act(() => root.render(<DecisionVisualEvidence ask={next} todo={todo} />));
      expect(host.querySelector("img")).toBeNull();
      allow();
      act(() => root.render(<DecisionVisualEvidence ask={next} todo={{ ...todo, id: "other" }} />));
      expect(host.querySelector("img")).toBeNull();
      allow();
      act(() => root.render(<DecisionVisualEvidence ask={{ ...next, asked_at: "2026-01-02T00:00:00Z" }} todo={{ ...todo, id: "other" }} />));
      expect(host.querySelector("img")).toBeNull();
    } finally {
      act(() => root.unmount());
    }
  });

  it("renders the allowed image and marks the server-rejected one unavailable", async () => {
    blobMock.mockResolvedValue(new Blob(["png"], { type: "image/png" }));
    const ask = {
      asked_at: "2026-01-01T00:00:00Z",
      visual_evidence: {
        screenshots: [
          { label: "Allowed chart", image_url: "/api/v1/todos/todo-1/images/decision-2026-01-01T00:00:00Z-0" },
          { label: "Outside scratch", unavailable: true },
        ],
      },
    } as unknown as TodoAsk;

    const { host, root } = mount(ask);
    await flush();

    expect(host.querySelector("img")).not.toBeNull();
    expect(host.textContent).toContain("Allowed chart");
    const missing = host.querySelector('[data-image-unavailable="true"]');
    expect(missing).not.toBeNull();
    expect(missing?.textContent).toContain("Outside scratch");
    expect(missing?.textContent).toContain(t("todos.image_unavailable"));
    // The rejected shot never triggers a blob fetch and never shows a broken image.
    expect(blobMock).toHaveBeenCalledTimes(1);
    root.unmount();
  });

  it("marks an image unavailable when the hub cannot serve its URL", async () => {
    blobMock.mockRejectedValue(new Error("404"));
    const ask = {
      asked_at: "2026-01-01T00:00:00Z",
      visual_evidence: {
        screenshots: [
          { label: "Vanished shot", image_url: "/api/v1/todos/todo-1/images/decision-2026-01-01T00:00:00Z-1" },
        ],
      },
    } as unknown as TodoAsk;

    const { host, root } = mount(ask);
    await flush();

    expect(host.querySelector("img")).toBeNull();
    const missing = host.querySelector('[data-image-unavailable="true"]');
    expect(missing?.textContent).toContain("Vanished shot");
    expect(missing?.textContent).toContain(t("todos.image_unavailable"));
    root.unmount();
  });

  it("never fetches another task, round or invalid slot", async () => {
    const asked_at = "2026-01-01T00:00:00Z";
    const shots = [
      `/api/v1/todos/other/images/decision-${asked_at}-0`,
      "/api/v1/todos/todo-1/images/decision-2025-01-01T00:00:00Z-1",
      `/api/v1/todos/todo-1/images/decision-${asked_at}-4`,
    ].map((image_url) => ({ image_url, preview_url: "https://example.com/image" }));
    const { host, root } = mount({ asked_at, visual_evidence: { screenshots: shots } } as TodoAsk);
    await flush();
    expect(blobMock).not.toHaveBeenCalled();
    expect(host.querySelector("img")).toBeNull();
    expect(host.querySelectorAll('[data-image-unavailable="true"]')).toHaveLength(3);
    act(() => root.unmount());
  });
});
