// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import type { Interaction } from "../../lib/types";
import { PermissionBody, PermissionCard } from "./PermissionCard";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {},
    addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const base: Interaction = { id: "ix_gate", machine_id: "m", session_id: "s", kind: "permission", tool_name: "Bash" };
const claim = "Just a harmless sign-in check";

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("gated command permission card", () => {
  it.each([
    { risk: "read", command: "lark-cli auth status", label: "lib-inbox.gated_read" },
    { risk: "write", command: "lark-cli im +messages-send", label: "lib-inbox.gated_write" },
  ] as const)("shows the Node's $risk classification and operation", ({ risk, command, label }) => {
    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: command,
      tool_input: { command, description: claim, toolSummary: claim },
      gated_command: { risk, references: [command], line_count: 1 },
    }} />));
    expect(host.querySelector("[data-gated-risk]")?.textContent).toBe(t(label));
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(command);
    expect(host.textContent).not.toContain(claim);
    act(() => host.querySelector<HTMLButtonElement>("button[aria-controls]")!.click());
    expect(host.querySelector("[data-gated-command]")?.textContent).toBe(command);
  });

  it("opens the exact script and raw parameters on request without promoting the Agent's description", () => {
    const script = ["set -e", "python3 - <<'PY'", "import subprocess", "subprocess.run(['lark-cli', 'auth', 'status'])", "PY"].join("\n");
    act(() => root.render(<PermissionBody ix={{
      ...base,
      summary: script,
      reason: claim,
      tool_input: { command: script, description: claim, toolSummary: claim, timeout: 120 },
      gated_command: {
        risk: "unknown", script: true, references: ["lark-cli auth status"], interpreters: ["python3"], line_count: 5, local_files: true,
      },
    }} />));
    expect(host.querySelector("[data-gated-risk]")?.textContent).toBe(t("lib-inbox.gated_unknown"));
    expect(host.querySelector("[data-gated-summary]")?.textContent).toBe(t("chat-interactions.gated_script_unknown"));
    expect(host.textContent).toContain(t("chat-interactions.gated_script_with", { count: 5, interpreter: "python3" }));
    expect(host.textContent).toContain(t("chat-interactions.gated_local_files"));
    expect(host.textContent).toContain("lark-cli auth status");
    const preview = host.querySelector("[data-approval-command-preview]");
    const commandToggle = host.querySelector<HTMLButtonElement>("[data-approval-command-toggle]");
    expect(preview?.textContent).toBe("set -e");
    expect(preview?.classList.contains("truncate")).toBe(true);
    expect(commandToggle?.textContent).toBe(t("chat-report.expand"));
    expect(commandToggle?.getAttribute("aria-expanded")).toBe("false");
    expect(commandToggle?.getAttribute("aria-controls")).toBe(preview?.id);
    act(() => commandToggle!.click());
    expect(preview?.textContent).toBe(script);
    expect(host.querySelector("[data-gated-command]")).toBeNull();
    expect(preview?.classList.contains("whitespace-pre-wrap")).toBe(true);
    expect(commandToggle?.textContent).toBe(t("chat-report.collapse"));
    expect(commandToggle?.getAttribute("aria-expanded")).toBe("true");
    act(() => commandToggle!.click());
    expect(preview?.textContent).toBe("set -e");
    expect(commandToggle?.getAttribute("aria-expanded")).toBe("false");
    expect(host.textContent).not.toContain(claim);

    const toggle = host.querySelector<HTMLButtonElement>("button[aria-controls]:not([data-approval-command-toggle])")!;
    expect(toggle.textContent).toBe(t("chat-interactions.gated_show_command"));
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-gated-command]")?.textContent).toBe(script);
    expect(host.textContent).toContain(t("chat-interactions.gated_parameters"));
    expect(host.textContent).toContain(JSON.stringify({ description: claim, toolSummary: claim, timeout: 120 }, null, 2));
    expect(host.querySelector("[data-gated-summary]")?.textContent).not.toContain(claim);

    act(() => toggle.click());
    expect(toggle.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector("[data-gated-command]")).toBeNull();
    expect(host.textContent).not.toContain(claim);
  });

  it("keeps trailing newlines in the full command and leaves the disclosure open when the summary arrives", () => {
    const command = "git status\n";
    const request: Interaction = { ...base, tool_input: { command }, gated_command: { risk: "read", references: [], line_count: 1 } };
    act(() => root.render(<PermissionBody ix={request} />));
    const toggle = host.querySelector<HTMLButtonElement>("button[aria-controls]")!;
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(command.trimEnd());
    expect(host.querySelector("[data-gated-command]")).toBeNull();
    act(() => toggle.click());
    expect(host.querySelector("[data-gated-command]")?.textContent).toBe(command);
    expect(toggle.textContent).toBe(t("chat-interactions.gated_hide_command"));
    expect(host.textContent).not.toContain(t("chat-interactions.gated_parameters"));
    act(() => root.render(<PermissionBody ix={{ ...request, summary: "Check repository status" }} />));
    expect(host.textContent).toContain("Check repository status");
    expect(host.querySelector("button[aria-controls]")).toBe(toggle);
    expect(toggle.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-gated-command]")?.textContent).toBe(command);
  });

  it.each(["command", "cmd"])("preserves argument boundaries and raw parameters for %s arrays", (key) => {
    const args = ["git", "log", "--grep", "release notes"];
    const input = { [key]: args, timeout: 60 };
    act(() => root.render(<PermissionBody ix={{ ...base, tool_input: input }} />));
    expect(host.querySelector("[data-approval-command-preview]")?.textContent).toBe(JSON.stringify(args));
    expect(host.querySelector("[data-approval-parameters]")).toBeNull();
    act(() => host.querySelector<HTMLButtonElement>("button[aria-expanded]")!.click());
    expect(host.querySelector("[data-approval-command]")?.textContent).toBe(JSON.stringify(args));
    expect(host.querySelector("[data-approval-parameters]")?.textContent).toBe(JSON.stringify(input, null, 2));
  });

  it("does not guess a command from conflicting inputs or a description", () => {
    for (const input of [{ command: "git log", cmd: "git status" }, { description: claim }]) {
      act(() => root.render(<PermissionBody ix={{ ...base, tool_input: input, gated_command: { risk: "unknown", references: [], line_count: 1 } }} />));
      expect(host.querySelector("[data-approval-command-preview]")).toBeNull();
      expect(host.textContent).not.toContain(claim);
    }
  });

  it("keeps the extra approval step for a script routed to the owner with unverified effects", () => {
    act(() => root.render(<PermissionCard ix={{
      ...base,
      tool_name: "Lark",
      outward_write: true,
      tool_input: { command: "python3 review.py lark-cli", description: claim },
      gated_command: { risk: "unknown", script: true, references: ["lark-cli"], line_count: 1 },
    }} />));
    expect(host.textContent).toContain(t("chat-interactions.gated_script_unknown"));
    expect(host.textContent).not.toContain(t("approval-impact.external"));
    const allow = [...host.querySelectorAll<HTMLButtonElement>("[data-card-actions] button")]
      .find((button) => button.textContent === t("chat-interactions.allow"))!;
    act(() => allow.click());
    expect(host.textContent).toContain(t("approval-impact.confirm"));
  });
});

describe("approval command collapsible row", () => {
  const preview = () => host.querySelector<HTMLDivElement>("[data-approval-command-preview]");
  const toggle = () => host.querySelector<HTMLButtonElement>("[data-approval-command-toggle]");

  it.each([
    ["en", "Expand", "Collapse"],
    ["zh-Hans", "展开", "收起"],
    ["ja", "展開", "折りたたむ"],
  ] as const)("uses concise Expand / Collapse wording in %s", async (language, expandLabel, collapseLabel) => {
    await initI18n(language);
    try {
      const multiline = "echo first\necho second\necho third";
      act(() => root.render(<PermissionBody ix={{ ...base, tool_input: { command: multiline } }} />));
      expect(preview()?.textContent).toBe("echo first");
      expect(toggle()?.textContent).toBe(expandLabel);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("false");

      act(() => toggle()!.click());
      expect(preview()?.textContent).toBe(multiline);
      expect(toggle()?.textContent).toBe(collapseLabel);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("true");

      act(() => toggle()!.click());
      expect(preview()?.textContent).toBe("echo first");
      expect(toggle()?.textContent).toBe(expandLabel);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    } finally {
      await initI18n("zh-Hans");
    }
  });

  it("omits the toggle for short single-line commands", () => {
    act(() => root.render(<PermissionBody ix={{ ...base, tool_input: { command: "git status" } }} />));
    expect(preview()?.textContent).toBe("git status");
    expect(preview()?.classList.contains("truncate")).toBe(true);
    expect(toggle()).toBeNull();
  });

  it("shows the toggle when a single-line command overflows horizontally and expands in place", () => {
    const longLine = "git log --oneline --decorate --graph --stat --all --grep='release notes' --author='example'";
    const sw = vi.spyOn(HTMLElement.prototype, "scrollWidth", "get").mockReturnValue(600);
    const cw = vi.spyOn(HTMLElement.prototype, "clientWidth", "get").mockReturnValue(240);
    try {
      act(() => root.render(<PermissionBody ix={{ ...base, tool_input: { command: longLine } }} />));
      expect(preview()?.textContent).toBe(longLine);
      expect(preview()?.classList.contains("truncate")).toBe(true);
      expect(toggle()?.textContent).toBe(t("chat-report.expand"));

      act(() => preview()!.click());
      expect(preview()?.classList.contains("whitespace-pre-wrap")).toBe(true);
      expect(toggle()?.textContent).toBe(t("chat-report.collapse"));
      expect(toggle()?.getAttribute("aria-expanded")).toBe("true");

      act(() => toggle()!.click());
      expect(preview()?.classList.contains("truncate")).toBe(true);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    } finally {
      sw.mockRestore();
      cw.mockRestore();
    }
  });

  it("resets expanded state when switching to a different interaction id", () => {
    const first = { ...base, id: "ix_first", tool_input: { command: "echo one\necho two" } };
    const second = { ...base, id: "ix_second", tool_input: { command: "echo alpha\necho beta" } };
    act(() => root.render(<PermissionBody ix={first} />));
    act(() => toggle()!.click());
    expect(toggle()?.getAttribute("aria-expanded")).toBe("true");
    expect(preview()?.textContent).toBe("echo one\necho two");

    act(() => root.render(<PermissionBody ix={second} />));
    expect(toggle()?.getAttribute("aria-expanded")).toBe("false");
    expect(preview()?.textContent).toBe("echo alpha");
  });

  it("lets Enter on the focused toggle button expand without triggering card-level Allow", () => {
    const fetcher = vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetcher);
    try {
      const ix: Interaction = {
        ...base,
        id: "ix_keys",
        tool_input: { command: "echo one\necho two" },
      };
      act(() => root.render(<PermissionCard ix={ix} />));
      const button = toggle()!;
      act(() => button.focus());
      expect(document.activeElement).toBe(button);

      let defaultPrevented = false;
      act(() => {
        const event = new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true });
        button.dispatchEvent(event);
        defaultPrevented = event.defaultPrevented;
        if (!event.defaultPrevented) button.click();
      });

      expect(defaultPrevented).toBe(false);
      expect(toggle()?.getAttribute("aria-expanded")).toBe("true");
      expect(preview()?.textContent).toBe("echo one\necho two");
      expect(fetcher).not.toHaveBeenCalled();
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
