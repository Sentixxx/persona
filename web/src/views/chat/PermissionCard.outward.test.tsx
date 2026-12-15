// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import type { Interaction } from "../../lib/types";
import { PermissionBody } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
const send: Interaction = {
  id: "ix_send", machine_id: "hub", session_id: "main", kind: "permission", tool_name: "Chat", outward_write: true,
  tool_input: { command: `ol POST /conversations/oc_ops/messages '{"text":"Deploy is done.\\n\\nPlease verify."}'` },
  gated_command: { risk: "write", references: ["ol"], line_count: 1 },
  message_preview: {
    target_name: "Ops room", target_id: "oc_ops", target_kind: "group", mentions: ["Alex", "Sam"],
    body: "Deploy is done.\n\nPlease verify.",
  },
};
const draw = (changes: Partial<Interaction>) => act(() => root.render(<PermissionBody ix={{ ...send, ...changes }} />));
const preview = () => host.querySelector<HTMLElement>("[data-message-preview]");
beforeEach(async () => {
  await initI18n("en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); });

it("shows recipient, mentions and plain text before the exact command", () => {
  draw({});
  const block = preview()!;
  const target = block.querySelector("[data-message-preview-target]")!;
  expect(target.textContent).toContain("Ops room");
  expect(target.textContent).toContain("oc_ops");
  expect(target.getAttribute("data-message-preview-target")).toBe("group");
  expect([...block.querySelectorAll("[data-message-preview-mentions] span")].map((item) => item.textContent)).toContain("@Alex");
  const body = block.querySelector<HTMLElement>("[data-message-preview-body]")!;
  expect(body.textContent).toBe("Deploy is done.\n\nPlease verify.");
  expect(body.className).toContain("whitespace-pre-wrap");
  expect(body.className).toContain("max-h-56");
  expect(body.className).toContain("overflow-y-auto");
  expect(block.querySelector("[data-message-preview-truncated]")).toBeNull();
  const toggle = host.querySelector<HTMLButtonElement>("button[aria-controls]")!;
  expect(block.compareDocumentPosition(toggle) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  expect(host.querySelector("[data-gated-command]")).toBeNull();
  act(() => toggle.click());
  expect(host.querySelector("[data-gated-command]")?.textContent).toBe(send.tool_input?.command);
});

it("falls back to the ID, marks truncation and never loads embedded content", () => {
  draw({ message_preview: { target_id: "oc_ops", body: "<img src='https://example.test'>", truncated: true } });
  expect(preview()?.textContent).toContain("oc_ops");
  expect(preview()?.querySelector("[data-message-preview-mentions]")).toBeNull();
  expect(preview()?.querySelector("[data-message-preview-truncated]")?.textContent).toContain("shortened");
  expect(preview()?.querySelector("img")).toBeNull();
  expect(preview()?.querySelector("[data-message-preview-body]")?.textContent).toBe("<img src='https://example.test'>");
});

it("omits incomplete, private and unrelated previews without changing command details", () => {
  for (const changes of [{ secret: true }, { outward_write: false }, { message_preview: {} }, { message_preview: { body: "hi" } }, { message_preview: undefined }]) {
    draw(changes);
    expect(preview()).toBeNull();
  }
  expect(host.querySelector("[data-approval-command-preview]")).not.toBeNull();
});
