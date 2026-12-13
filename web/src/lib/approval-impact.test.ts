import { describe, expect, it } from "vitest";
import serializedEdit from "./testdata/codex-file-approval.json";
import { approvalImpact } from "./approval-impact";
import type { Interaction } from "./types";

const card = (tool_name: string, tool_input: Interaction["tool_input"] = {}): Interaction =>
  ({ id: "pending", machine_id: "m", session_id: "s", kind: "permission", tool_name, tool_input });

describe("the effect of a tool approval", () => {
  it.each([
    ["git push origin feature", "push"], ["g'it' p\"us\"h origin feature", "push"],
    ["git${IFS}push origin feature", "push"], ["git -C repo push", "push"],
    ["cd repo && git push", "push"], ["git -C repo status", null], ["ls;", null],
    ["ls &&", "unknown"], ["git -C //shared/repo status", "unknown"], ["terraform destroy", "deploy"], ["terraform apply", "deploy"], ["npm publish", "publish"],
    ["kubectl apply -f demo.yml", "deploy"], ["kubectl rollout restart deployment/example", "deploy"],
    ["kubectl rollout status deployment/example", "remote_read"], ["kubectl rollout history deployment/example", "remote_read"], ["mail team@example.com", "send"],
    ["gh issue comment 3 --body 'Ready'", "send"], ["ls -la", null], ["git status", null],
    ["pwd && ls | wc -l", null], ["echo 'git push'", null],
    ["sh -c 'custom-script'", "unknown"], ["tool-from-extension", "unknown"],
    ["ls $(custom-script)", "unknown"], ["ls; 'unfinished", "unknown"],
    ["cat <(custom-script)", "unknown"], ["npm test", "unknown"], ["", "unknown"],
  ])("%s", (command, expected) => {
    expect(approvalImpact(card("Bash", { command }))).toBe(expected);
  });

  it("leaves uncertain escaped line endings for review", () => {
    for (const slashes of [1, 2, 3]) {
      const command = "echo sample " + "\\".repeat(slashes) + "\n" + "pwd";
      expect(approvalImpact(card("Bash", { command }))).toBe("unknown");
    }
  });

  it("requires a known local destination for every file a tool or patch can change", () => {
    for (const tool of ["Write", "Edit", "MultiEdit", "Read"]) {
      expect(approvalImpact(card(tool, { file_path: String.raw`\\server\share\draft.txt` }))).toBe("unknown");
      expect(approvalImpact(card(tool, { file_path: "smb://server/share/draft.txt" }))).toBe("unknown");
      expect(approvalImpact(card(tool, { file_path: "/project/draft.txt", old_string: "a", new_string: "b" }))).toBeNull();
      expect(approvalImpact(card(tool))).toBe("unknown");
    }
    expect(approvalImpact(card("NotebookEdit", { notebook_path: "//server/share/draft.ipynb" }))).toBe("unknown");
    const patch = "*** Begin Patch\n*** Update File: draft.txt\n*** Move to: ";
    expect(approvalImpact(card("apply_patch", { workdir: "/project", input: patch + "done.txt\n*** End Patch" }))).toBeNull();
    expect(approvalImpact(card("apply_patch", { workdir: "/project", input: patch + "//server/share/done.txt\n*** End Patch" }))).toBe("unknown");
    expect(approvalImpact(card("apply_patch", { input: "unrecognized patch" }))).toBe("unknown");
  });

  it("checks the working directory for relative targets and requires complete operation data", () => {
    const write = card("Write", { file_path: "draft.txt", content: "text" });
    expect(approvalImpact({ ...write, cwd: "//shared/project" })).toBe("unknown");
    expect(approvalImpact(write)).toBe("unknown");
    expect(approvalImpact(card("Write", { ...write.tool_input, workdir: "/project" }))).toBeNull();
    expect(approvalImpact(card("Write", { ...write.tool_input, workdir: "//shared/project" }))).toBe("unknown");
    expect(approvalImpact(card("Edit", { file_path: "/project/first.txt" }))).toBe("unknown");
  });

  it("uses every available Codex destination and treats missing scopes as incomplete", () => {
    // Captured from item/fileChange/requestApproval after item/started supplied one local and one shared path.
    const edit = { ...card("Edit"), ...serializedEdit };
    expect(approvalImpact(edit)).toBe("external");
    expect(approvalImpact({ ...edit, always_keys: undefined })).toBe("unknown");
    expect(approvalImpact({ ...edit, always_keys: [edit.always_keys[0]] })).toBe("unknown");
  });

  it("keeps argv boundaries and honors the command tool's alternative input", () => {
    expect(approvalImpact(card("shell", { command: ["bash", "-lc", "git push"] }))).toBe("push");
    expect(approvalImpact(card("shell", { command: ["echo", "git push"] }))).toBeNull();
    expect(approvalImpact(card("exec_command", { cmd: "npm publish" }))).toBe("publish");
    expect(approvalImpact(card("shell", { command: ["ls", 1] }))).toBe("unknown");
    expect(approvalImpact(card("Bash", { description: "Only reads a file" }))).toBe("unknown");
  });

  it("uses structured tool names and trusted outgoing-message fields, independent of the summary", () => {
    expect(approvalImpact(card("mcp__github__push_files"))).toBe("push");
    expect(approvalImpact(card("mcp__host__deploy"))).toBe("deploy");
    expect(approvalImpact(card("mail_send"))).toBe("send");
    expect(approvalImpact({ ...card("Bash"), outward_write: true })).toBe("external");
    expect(approvalImpact({
      ...card("Lark"),
      outward_write: true,
      gated_command: { risk: "unknown", script: true, line_count: 6 },
    })).toBe("unknown");
    expect(approvalImpact({ ...card("Bash"), editable_text: "Hello" })).toBe("send");
    expect(approvalImpact({
      ...card("custom_outbound"),
      sender_options: [{ key: "larkcli:bot", label: "Bot", connector: "larkcli", identity: "bot" }],
    })).toBe("send");
    expect(approvalImpact(card("Write", { file_path: "/project/draft.txt", content: "git push" }))).toBeNull();
    expect(approvalImpact(card("mcp__custom__Read"))).toBe("unknown");
  });

  it.each([
    ["send_command_input", "unknown"],
    ["send_input", "unknown"],
    ["  SEND_COMMAND_INPUT\t", "unknown"],
    ["\tSend_Input ", "unknown"],
    ["mcp__mail__send_input", "send"],
    ["mcp__slack__send_message", "send"],
    ["mcp__terminal__send_command_input", "send"],
    ["__send_input", "send"],
    ["mail__send_input", "send"],
    ["send_message", "send"],
    ["send_input_extra", "send"],
  ] as const)("distinguishes the exact bare terminal input tool %s", (tool, expected) => {
    expect(approvalImpact(card(tool))).toBe(expected);
  });

  it("preserves trusted risk and outward fields on bare terminal input tools", () => {
    for (const tool of ["send_command_input", "send_input"]) {
      expect(approvalImpact({ ...card(tool), outward_write: true })).toBe("external");
      expect(approvalImpact({ ...card(tool), editable_text: "Hello" })).toBe("send");
      expect(approvalImpact({ ...card(tool), mcp_server_name: "mail" })).toBe("send");
      expect(approvalImpact({ ...card(tool), gated_command: { risk: "unknown", script: true, line_count: 1 } })).toBe("unknown");
    }
  });
});

describe("commands the manager proved read-only", () => {
  // An Agent's inspection, exactly as run in a re-test: a pipeline and a sequence of reads.
  const inspection = `find ~/persona-test-hub -maxdepth 3 -not -path '*/.*' | sort | head -100; echo "---"; du -sh ~/persona-test-hub/*`;
  const proven = (tool_input: Record<string, unknown>, tool_name = "Bash"): Interaction => ({ ...card("Bash"), tool_name, tool_input, read_only_command: true });

  it.each([
    ["Claude Code", proven({ command: inspection, description: "List the files" })],
    ["Codex app-server", proven({ command: inspection })],
    ["Codex screen", proven({ title: "Would you like to run the following command?", command: inspection, detail: "" })],
    ["Codex exec_command", proven({ cmd: inspection, workdir: "/home/example" }, "exec_command")],
    ["a shell argv", proven({ command: ["bash", "-lc", inspection] }, "shell")],
  ])("allows %s's proven read-only command in one step on the card", (_, ix) => {
    expect(approvalImpact(ix, true)).toBeNull();
  });

  it("settles what this page cannot read", () => {
    const ix = proven({ command: "find . -type f 2>/dev/null | sort | head -20 && wc -l < notes.txt" });
    const unread = { ...ix, read_only_command: undefined };
    expect(approvalImpact(ix, true)).toBeNull();
    expect(approvalImpact(ix)).toBe("unknown");
    expect(approvalImpact(unread, true)).toBe("unknown");
  });

  it("keeps every other command on its path: the manager never marks these", () => {
    for (const [command, confirmation] of [
      ["find . -delete", "unknown"],
      ["find . -exec rm {} \\;", "unknown"],
      ["ls > out.txt", "unknown"],
      ["cat a | tee b", "unknown"],
      ["sort -o f x", "unknown"],
      ["echo $(rm -rf x)", "unknown"],
      ["du -sh x; rm y", "unknown"],
      ["PATH=/tmp/x ls", "unknown"],
      ["bash -c 'ls'", "unknown"],
      ["ls | xargs rm", "unknown"],
    ] as const) {
      const ix: Interaction = { ...card("Bash"), tool_input: { command } };
      expect(approvalImpact(ix, true), command).toBe(confirmation);
    }
  });

  it("ignores the mark where it does not apply or this page reads an effect", () => {
    const gated: Interaction = { ...proven({ command: "ls" }), gated_command: { risk: "unknown", script: true, references: [], line_count: 1 } };
    expect(approvalImpact(gated, true)).toBe("unknown");
    expect(approvalImpact({ ...card("Bash"), tool_name: "Write", tool_input: { file_path: "//server/share/file.txt" }, read_only_command: true }, true)).toBe("unknown");
    const removes = proven({ command: "du -sh x; rm y" });
    expect(approvalImpact(removes, true)).toBe("unknown");
    const pushes = proven({ command: "git push origin main" });
    expect(approvalImpact(pushes)).toBe("push");
    expect(approvalImpact(pushes, true)).toBe("push");
  });
});
