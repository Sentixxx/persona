// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { expect, it, vi } from "vitest";
import { TeamModeGroup } from "./TeamModeGroup";
import type { AssistantState } from "./types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
vi.mock("../../../lib/store", () => ({ refreshAssistant: vi.fn(() => Promise.resolve(true)) }));

it("switches the main conversation to team mode and back", async () => {
  let info: AssistantState | null = { manager: "m1", main: "main" };
  const setInfo = vi.fn((next: React.SetStateAction<AssistantState | null>) => { info = typeof next === "function" ? next(info) : next; });
  const scopedApi = vi.fn(async (_path: string, init?: { json?: { mode?: string } }) => init?.json?.mode === "team"
    ? { main_mode: "team", main_front: "team-front", main_front_machine_id: "hub" } : { main_mode: "single_agent", main_front: "team-front" });
  const host = document.createElement("div");
  const root = createRoot(host);
  const render = () => act(() => root.render(<TeamModeGroup manager="m1" info={info} scopedApi={scopedApi as never} setInfo={setInfo} />));
  render();
  const toggle = () => host.querySelector<HTMLElement>('[role="switch"]')!;
  expect(toggle().getAttribute("aria-checked")).toBe("false");
  await act(async () => { toggle().click(); });
  expect(scopedApi).toHaveBeenCalledWith("/assistant/main-mode", { method: "POST", json: { mode: "team" } });
  render();
  expect(info).toMatchObject({ main_mode: "team", main_front: "team-front" });
  expect(toggle().getAttribute("aria-checked")).toBe("true");
  await act(async () => { toggle().click(); });
  expect(scopedApi).toHaveBeenLastCalledWith("/assistant/main-mode", { method: "POST", json: { mode: "single_agent" } });
  render();
  expect(toggle().getAttribute("aria-checked")).toBe("false");
  act(() => root.unmount());
});
