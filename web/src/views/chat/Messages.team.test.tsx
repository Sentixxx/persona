// @vitest-environment jsdom
// The team-mode front's own items (docs/assistant/team-mode.md): an execution report is a card shown whole, a notice
// is one line.
import { renderToStaticMarkup } from "react-dom/server";
import { expect, it } from "vitest";
import type { UserMessage } from "../../lib/turns";
import { InjectedHint } from "./Messages";

const msg = (injected: object) => ({ id: "x", text: "", images: [], contexts: [], injected }) as unknown as UserMessage;

it("shows an execution report whole", () => {
  const html = renderToStaticMarkup(<InjectedHint sid="team-front" msg={msg({ kind: "system", state: "team_digest", title: "main",
    line: "Report from the execution layer (done)", detail: "Both pools **stream**.\nhttps://example.com/pr/1" })} />);
  expect(html).toContain('data-injected="team_digest"');
  expect(html).toContain("Report from the execution layer (done)");
  expect(html).toContain("<strong>stream</strong>");
  expect(html).toContain("https://example.com/pr/1");
});

it("shows a team notice as one line", () => {
  const html = renderToStaticMarkup(<InjectedHint sid="team-front" msg={msg({ kind: "system", state: "team_notice", title: "delegated",
    line: "Handed to the execution layer: check the pools" })} />);
  expect(html).toContain('data-injected="system"');
  expect(html).toContain("Handed to the execution layer: check the pools");
  expect(html).not.toContain("team_digest");
});
