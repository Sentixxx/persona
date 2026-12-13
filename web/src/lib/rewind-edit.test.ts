import { describe, expect, it } from "vitest";
import { prepareEditableMessage } from "./rewind-edit";
import { parseUserText } from "./turns";

describe("prepareEditableMessage buildWireText", () => {
  it.each(["compaction-recovery", "context"])("keeps the picked quote when editing an input with recovery kind %s", (kind) => {
    const recovery = `<persona-context kind="${kind}" title="Compaction recovery" checkpoint="cp-1">[state | project] Private state</persona-context>`;
    const quote = '<persona-context kind="context" title="Trip notes" url="">Confirmed dates</persona-context>';
    const raw = `${recovery}\n\n${quote}\n\nWhat should I book?`;
    const target = prepareEditableMessage({
      id: "u1", ...parseUserText(raw), rawInput: [{ id: "u1", seq: 1, role: "user", kind: "text", text: raw }],
    });
    expect(target.editableText).toBe("What should I book?");
    expect(target.buildWireText("Please compare trains.")).toBe(`${quote}\n\nPlease compare trains.`);
  });
});
