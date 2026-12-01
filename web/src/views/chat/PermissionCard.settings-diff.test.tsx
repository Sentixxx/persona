// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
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
});
import { PermissionBody } from "./PermissionCard";
import { t } from "../../i18n";
import type { Interaction } from "../../lib/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const render = (ix: Interaction) => {
  act(() => {
    root.render(<PermissionBody ix={ix} />);
  });
};

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("PermissionBody persona_settings diff preview", () => {
  it("renders wrapped line-level diff and expandable full before/after for long multi-line notes", () => {
    const unchanged = Array.from({ length: 10 }, (_, i) => `第 ${i + 1} 行保留不变的背景信息。`).join("\n");
    const before = `${unchanged}\n末尾规则：默认详细说明。`;
    const after = `${unchanged}\n末尾规则：优先给简短结论。`;
    const ix: Interaction = {
      id: "ix_notes",
      machine_id: "hub",
      session_id: "main",
      kind: "permission",
      tool_name: "persona_settings",
      summary: "改「关于我」：…默认详细说明。 → …优先给简短结论。",
      tool_input: {
        setting: "关于我",
        key: "assistant.notes",
        action: "set",
        before,
        after,
      },
    };

    render(ix);

    const diffHost = host.querySelector("[data-settings-diff]");
    expect(diffHost).not.toBeNull();
    expect(diffHost!.querySelector('[data-diff-wrap="true"]')).not.toBeNull();
    expect(host.querySelector("[data-settings-diff-header]")?.textContent).toContain("关于我");
    expect(host.querySelector("[data-settings-diff-header]")?.textContent).toContain("+1");
    expect(host.querySelector("[data-settings-diff-header]")?.textContent).toContain("−1");

    const delLines = [...diffHost!.querySelectorAll('[data-diff-line="del"]')].map((el) => el.textContent);
    const addLines = [...diffHost!.querySelectorAll('[data-diff-line="add"]')].map((el) => el.textContent);
    expect(delLines.some((line) => line?.includes("默认详细说明"))).toBe(true);
    expect(addLines.some((line) => line?.includes("优先给简短结论"))).toBe(true);
    expect(diffHost!.querySelector("[data-diff-gap]")).not.toBeNull();

    // Full before/after is collapsed initially and expands on click.
    expect(host.querySelector("[data-settings-full-change]")).toBeNull();
    const toggle = host.querySelector<HTMLButtonElement>("[data-settings-full-toggle]")!;
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-settings-full-before]")?.textContent).toBe(before);
    expect(host.querySelector("[data-settings-full-after]")?.textContent).toBe(after);

    // Raw input toggle stays available and shows the real parameters.
    const rawBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.includes(t("chat-interactions.show_input")),
    )!;
    act(() => rawBtn.click());
    expect(host.textContent).toContain("assistant.notes");
    expect(host.textContent).toContain("优先给简短结论");
  });

  it("renders diff preview for long single-line (>80 chars) non-sensitive settings and shows optional safety note", () => {
    const prefix = "Long single-line setting description with plenty of shared context before the edit: ";
    const ix: Interaction = {
      id: "ix_long_single",
      machine_id: "hub",
      session_id: "main",
      kind: "permission",
      tool_name: "persona_settings",
      summary: "Change setting",
      tool_input: {
        setting: "Standing authorizations",
        key: "assistant.standing_authorizations",
        action: "set",
        before: `${prefix}old-tail`,
        after: `${prefix}new-tail`,
        note: "Allows sending outward messages in one chat.",
      },
    };

    render(ix);

    expect(host.querySelector("[data-settings-diff]")).not.toBeNull();
    expect(host.textContent).toContain("Allows sending outward messages in one chat.");
    expect(host.textContent).toContain("old-tail");
    expect(host.textContent).toContain("new-tail");
  });

  it("keeps short single-line settings compact while preserving raw input details", () => {
    const ix: Interaction = {
      id: "ix_short",
      machine_id: "hub",
      session_id: "main",
      kind: "permission",
      tool_name: "persona_settings",
      summary: "Compact idle conversations: off → on",
      tool_input: {
        setting: "Compact idle conversations",
        key: "assistant.idle_auto_compact",
        action: "set",
        value: true,
      },
    };

    render(ix);

    expect(host.querySelector("[data-settings-diff]")).toBeNull();
    expect(host.querySelector("[data-settings-full-toggle]")).toBeNull();
    expect(host.querySelector("pre")?.textContent).toBe("Compact idle conversations: off → on");

    const rawBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.includes(t("chat-interactions.show_input")),
    )!;
    act(() => rawBtn.click());
    expect(host.textContent).toContain("assistant.idle_auto_compact");
  });

  it("never renders diff or plaintext before/after for redacted or secret-field settings", () => {
    const secretPayload = {
      setting: "Mail accounts",
      key: "mail.accounts",
      action: "add",
      redacted: true,
      // Even if a malformed payload carried before/after, client guards refuse to render them.
      before: "line1\nexample-secret-before",
      after: "line1\nexample-secret-after",
    };
    const redactedIx: Interaction = {
      id: "ix_redacted",
      machine_id: "hub",
      session_id: "main",
      kind: "permission",
      tool_name: "persona_settings",
      summary: "Add mail account me@example.com",
      tool_input: secretPayload,
    };

    render(redactedIx);
    expect(host.querySelector("[data-settings-diff]")).toBeNull();
    expect(host.querySelector("[data-settings-full-toggle]")).toBeNull();
    expect(host.textContent).not.toContain("example-secret-before");
    expect(host.textContent).not.toContain("example-secret-after");

    const secretFieldIx: Interaction = {
      id: "ix_secret_field",
      machine_id: "hub",
      session_id: "main",
      kind: "permission",
      tool_name: "persona_settings",
      summary: "Add mail account me@example.com",
      fields: [{ key: "password", label: "Password", secret: true }],
      tool_input: {
        setting: "Mail accounts",
        key: "mail.accounts",
        action: "add",
        before: "line1\nexample-secret-before",
        after: "line1\nexample-secret-after",
      },
    };
    render(secretFieldIx);
    expect(host.querySelector("[data-settings-diff]")).toBeNull();
    expect(host.querySelector("[data-settings-full-toggle]")).toBeNull();
  });

  it("falls back cleanly for legacy persona_settings cards without before/after", () => {
    const ix: Interaction = {
      id: "ix_legacy",
      machine_id: "hub",
      session_id: "main",
      kind: "permission",
      tool_name: "persona_settings",
      summary: "Change About me: old → new",
      tool_input: { setting: "About me", action: "set" },
    };
    render(ix);
    expect(host.querySelector("[data-settings-diff]")).toBeNull();
    expect(host.querySelector("pre")?.textContent).toBe("Change About me: old → new");
  });
});
