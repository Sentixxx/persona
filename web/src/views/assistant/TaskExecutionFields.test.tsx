// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Task } from "../../lib/routines";

const navigateMock = vi.fn();
vi.mock("../../lib/router", async (orig) => ({
  ...(await orig<typeof import("../../lib/router")>()),
  navigate: (...args: unknown[]) => navigateMock(...args),
}));

const { initI18n } = await import("../../i18n");
const { TaskExecutionFields } = await import("./TaskExecutionFields");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("TaskExecutionFields execution pool alignment", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(async () => {
    await initI18n("en");
    navigateMock.mockReset();
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
  });

  it("shows execution pool routing without legacy launcher or model pickers", async () => {
    const task: Task = {
      id: "task-1",
      title: "Daily summary",
      prompt: "Summarize updates",
      repeat: "daily",
      enabled: true,
    };

    await act(async () => {
      root.render(<TaskExecutionFields draft={task} disabled={false} onChange={vi.fn()} />);
    });

    expect(host.textContent).toContain("Follow execution pool");
    expect(host.querySelectorAll("select").length).toBe(1);
    const manageBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes("Manage pools"));
    expect(manageBtn).toBeTruthy();

    await act(async () => {
      manageBtn!.click();
    });
    expect(navigateMock).toHaveBeenCalledWith("/pools");
  });

  it("allows clearing legacy launcher/model overrides back to execution pool defaults", async () => {
    const onChange = vi.fn();
    const task: Task = {
      id: "task-2",
      title: "Legacy routine",
      prompt: "Run checks",
      repeat: "daily",
      enabled: true,
      launcher: "claude",
      model: "claude-opus-4",
      effort: "high",
    };

    await act(async () => {
      root.render(<TaskExecutionFields draft={task} disabled={false} onChange={onChange} />);
    });

    const clearBtn = Array.from(host.querySelectorAll("button")).find((b) => b.textContent?.includes("Clear override"));
    expect(clearBtn).toBeTruthy();

    await act(async () => {
      clearBtn!.click();
    });
    expect(onChange).toHaveBeenCalledWith({ launcher: "", model: "", effort: "" });
  });
});
