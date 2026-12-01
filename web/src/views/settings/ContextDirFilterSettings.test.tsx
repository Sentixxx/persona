// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { api } from "../../lib/api";
import { ContextDirFilterSettings } from "./ContextDirFilterSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.mock("../../lib/api", () => ({
  api: vi.fn(),
  ApiError: class ApiError extends Error {
    status: number;
    constructor(status: number, message: string) {
      super(message);
      this.status = status;
    }
  },
  errorText: (e: unknown) => (e instanceof Error ? e.message : String(e)),
}));

vi.mock("../../lib/store", () => ({
  useStore: (sel: (s: { machines: { id: string; name: string }[] }) => unknown) =>
    sel({ machines: [{ id: "mac-1", name: "Studio Mac" }] }),
}));

const apiMock = vi.mocked(api);

afterEach(() => {
  apiMock.mockReset();
});

async function flush() {
  await act(async () => {
    await Promise.resolve();
  });
}

describe("ContextDirFilterSettings", () => {
  it("defaults the add-rule flow to whitelist-first and saves an allowed folder", async () => {
    await initI18n("en");
    apiMock
      .mockResolvedValueOnce({ configured: false, mode: "", rules: [], can_write: true })
      .mockResolvedValueOnce({
        configured: true,
        mode: "whitelist",
        rules: [{ machine_id: "*", pattern: "~/work/persona", action: "include", enabled: true }],
        can_write: true,
      });

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(<ContextDirFilterSettings manager="default" />));
      await flush();

      const actionSelect = host.querySelector<HTMLSelectElement>('select[aria-label="Rule action"]')!;
      expect(actionSelect.value).toBe("include");

      const input = host.querySelector<HTMLInputElement>('input[aria-label="Folder path or glob"]')!;
      await act(async () => {
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
        setter.call(input, "~/work/persona/");
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });

      const addBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Add rule"))!;
      expect(addBtn.disabled).toBe(false);
      await act(async () => addBtn.click());
      await flush();

      expect(apiMock).toHaveBeenLastCalledWith(
        "/assistant/context-filter",
        expect.objectContaining({
          method: "PUT",
          json: {
            mode: "whitelist",
            rules: [{ machine_id: "*", pattern: "~/work/persona", action: "include", enabled: true }],
          },
        }),
      );
      expect(host.textContent).toContain("~/work/persona");
    } finally {
      act(() => root.unmount());
      host.remove();
    }
  });

  it("rejects invalid patterns and supports toggling and removing rules", async () => {
    await initI18n("en");
    apiMock
      .mockResolvedValueOnce({
        configured: true,
        mode: "whitelist",
        rules: [{ machine_id: "mac-1", pattern: "~/work/*", action: "include", enabled: true }],
        can_write: true,
      })
      .mockResolvedValueOnce({
        configured: true,
        mode: "whitelist",
        rules: [{ machine_id: "mac-1", pattern: "~/work/*", action: "include", enabled: false }],
        can_write: true,
      })
      .mockResolvedValueOnce({
        configured: true,
        mode: "whitelist",
        rules: [],
        can_write: true,
      });

    const host = document.createElement("div");
    document.body.append(host);
    const root = createRoot(host);
    try {
      await act(async () => root.render(<ContextDirFilterSettings />));
      await flush();

      expect(host.textContent).toContain("Studio Mac");
      expect(host.textContent).toContain("~/work/*");

      // Invalid relative pattern keeps Add disabled and shows validation hint.
      const input = host.querySelector<HTMLInputElement>('input[aria-label="Folder path or glob"]')!;
      await act(async () => {
        const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
        setter.call(input, "relative/bad");
        input.dispatchEvent(new Event("input", { bubbles: true }));
      });
      const addBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Add rule"))!;
      expect(addBtn.disabled).toBe(true);
      expect(host.textContent).toContain("Start with /, ~/, or *");

      // Toggle existing rule off.
      const toggle = host.querySelector<HTMLButtonElement>('[role="switch"]')!;
      await act(async () => toggle.click());
      await flush();
      expect(apiMock).toHaveBeenLastCalledWith(
        "/assistant/context-filter",
        expect.objectContaining({
          method: "PUT",
          json: {
            mode: "whitelist",
            rules: [{ machine_id: "mac-1", pattern: "~/work/*", action: "include", enabled: false }],
          },
        }),
      );

      // Remove rule.
      const removeBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("Remove"))!;
      await act(async () => removeBtn.click());
      await flush();
      expect(apiMock).toHaveBeenLastCalledWith(
        "/assistant/context-filter",
        expect.objectContaining({
          method: "PUT",
          json: { mode: "whitelist", rules: [] },
        }),
      );
    } finally {
      act(() => root.unmount());
      host.remove();
    }
  });
});
