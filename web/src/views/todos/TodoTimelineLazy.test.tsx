// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("./TodoTimeline", () => ({
  TodoTimelineSection: () => <div data-testid="todo-timeline-section" />,
}));

const { TodoTimeline } = await import("./TodoTimelineLazy");

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("TodoTimelineLazy accessibility", () => {
  it("renders no focusable unlabeled button while the chunk is pending", () => {
    act(() => root.render(<TodoTimeline todoId="t1" />));
    const buttons = [...host.querySelectorAll("button")];
    expect(buttons).toHaveLength(0);
    for (const button of buttons) {
      expect(button.getAttribute("aria-label") || button.textContent?.trim()).toBeTruthy();
    }
  });

  it("renders the section once the chunk loads without a leftover retry button", async () => {
    await act(async () => {
      root.render(<TodoTimeline todoId="t1" />);
      await Promise.resolve();
      await Promise.resolve();
    });
    expect(host.querySelector("[data-testid=todo-timeline-section]")).toBeTruthy();
    expect(host.querySelectorAll("button")).toHaveLength(0);
  });
});
