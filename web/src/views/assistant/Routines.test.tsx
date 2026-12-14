// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setToken } from "../../lib/api";
import { resetManagerChoice } from "../../lib/manager-choice";
import { Routines } from "./Routines";

vi.hoisted(() => {
  const globals = globalThis as Record<string, unknown>;
  globals.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  globals.IS_REACT_ACT_ENVIRONMENT = true;
});

afterEach(() => {
  resetManagerChoice();
  setToken("");
  vi.unstubAllGlobals();
});

it("shows badges, filters by tag and keeps legacy tasks without tags", async () => {
  setToken("routine-test");
  const task = { id: "tagged", title: "Daily summary", prompt: "Summarize", repeat: "daily", time: "09:00", enabled: true };
  const tasks = [{ ...task, tags: ["work", "daily"] }, { ...task, id: "legacy", title: "Legacy task" }];
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ tasks, runs: [], providers: [], conversations: [] })));
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => root.render(<Routines onToggleSidebar={() => {}} />));
    const rowOf = (title: string) => [...host.querySelectorAll('[role="button"]')].find((row) => row.getAttribute("aria-label")?.includes(title));
    expect(rowOf(task.title)?.textContent).toContain("work");
    expect(rowOf("Legacy task")).toBeDefined();
    const filters = host.querySelector(`[role="group"][aria-label="${t("assistant-routines.filter_tags")}"]`)!;
    const choose = (label: string) => [...filters.querySelectorAll("button")].find((button) => button.textContent === label)!;
    await act(async () => choose("work").click());
    expect(rowOf("Legacy task")).toBeUndefined();
    expect(rowOf(task.title)).toBeDefined();
    expect(choose("work").getAttribute("aria-pressed")).toBe("true");
    await act(async () => choose(t("assistant-routines.all_tags")).click());
    expect(rowOf("Legacy task")).toBeDefined();
  } finally {
    act(() => root.unmount());
    host.remove();
  }
});
