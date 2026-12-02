// The wait line must not add to the first screen: ChatView imports only the slot, the line and its copy load lazily.
import { readFileSync } from "node:fs";
import { expect, it } from "vitest";

it("keeps the wait line and its copy outside the first screen", () => {
  const chat = readFileSync(new URL("./ChatView.tsx", import.meta.url), "utf8");
  const slot = readFileSync(new URL("./WaitPhaseSlot.tsx", import.meta.url), "utf8");
  const namespaces = JSON.parse(readFileSync(new URL("../../i18n/startup-namespaces.json", import.meta.url), "utf8"));
  expect(chat).not.toMatch(/^import[^;]*from\s+["']\.\/WaitPhaseLine["']/m);
  expect(slot).not.toMatch(/^import[^;]*from\s+["']\.\/WaitPhaseLine["']/m);
  expect(slot).toMatch(/lazy\(\(\) => import\("\.\/WaitPhaseLine"\)/);
  expect(namespaces.some((n: string) => n === "chat-waitphase" || n.startsWith("chat-waitphase."))).toBe(false);
});
