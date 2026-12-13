import type { Locator, Page } from "@playwright/test";
import { AT, expect, MACHINE, MAIN_ID, test } from "./fixtures/mock-hub";

test.describe.configure({ mode: "default" });

const reply = [
  "## Release checklist",
  "",
  "> Steps to follow:",
  ">",
  "> 3. **Check** the draft.",
  ">    - Use `review` first.",
  "> 4. Open [the guide](https://example.com/guide?lang=en&token=sample-token&sig=sample-signature).",
  "",
  "```sh",
  "npm test",
  "```",
].join("\n");

function chatItems(path: string) {
  if (path !== `/sessions/${MACHINE.id}/${MAIN_ID}/items`) return;
  return {
    items: [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "What should I review?", ts: AT },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: reply, ts: AT },
    ],
    has_more: false,
  };
}

type Paste = { text: string; html: string };

// Read what a real paste target receives, including on HTTP where navigator.clipboard is absent.
async function pasteFromClipboard(page: Page): Promise<Paste> {
  const target = page.locator("#paste-target");
  await page.evaluate(() => {
    document.getElementById("paste-target")?.remove();
    const input = document.createElement("textarea");
    input.id = "paste-target";
    input.style.cssText = "position:fixed;top:0;left:0;opacity:0";
    input.addEventListener("paste", (event) => {
      event.preventDefault();
      input.dataset.paste = JSON.stringify({
        text: event.clipboardData?.getData("text/plain"),
        html: event.clipboardData?.getData("text/html"),
      });
    }, { once: true });
    document.body.append(input);
    input.focus();
  });
  await page.keyboard.press("ControlOrMeta+v");
  await expect(target).toHaveAttribute("data-paste", /./);
  return JSON.parse((await target.getAttribute("data-paste"))!);
}

async function copyAndPaste(button: Locator, text: string | RegExp): Promise<Paste> {
  await button.click();
  let paste: Paste = { text: "", html: "" };
  await expect.poll(async () => {
    paste = await pasteFromClipboard(button.page());
    return paste.text;
  }).toMatch(text);
  return paste;
}

for (const protocol of ["http", "https"] as const) {
  test(`copies formatted replies and plain code over ${protocol}`, async ({ openApp, context }) => {
    const origin = `${protocol}://clipboard.example.test`;
    if (protocol === "https") await context.grantPermissions(["clipboard-write"], { origin });
    const page = await openApp({
      origin,
      theme: protocol === "http" ? "light" : "dark",
      apiOverride: chatItems,
    });
    expect(await page.evaluate(() => [window.isSecureContext, typeof navigator.clipboard?.write]))
      .toEqual(protocol === "https" ? [true, "function"] : [false, "undefined"]);

    const replyBar = page.locator("[data-reply-bar]");
    const copyReply = replyBar.getByRole("button", { name: "Copy message", exact: true });
    const copied = await copyAndPaste(copyReply, "## Release checklist");
    expect.soft(copied.text).toBe(reply);
    expect.soft(copied.html).toMatch(/<h2>Release checklist<\/h2>[\s\S]*<blockquote>[\s\S]*<ol start="3">[\s\S]*<pre><code/);
    expect.soft(copied.html).toContain("https://example.com/guide?lang=en");
    expect.soft(copied.html).toMatch(/<strong>Check<\/strong>[\s\S]*<ul>[\s\S]*<code>review<\/code>/);
    expect.soft(copied.html).not.toMatch(/token=|sig=|<button|data-code-bar|aria-hidden/);

    const code = await copyAndPaste(page.getByRole("button", { name: "Copy code", exact: true }), /^npm test$/);
    expect(code).toEqual({ text: "npm test", html: "" });

    await page.getByRole("heading", { name: "Release checklist" }).click({ button: "right" });
    const menu = await copyAndPaste(page.getByRole("menuitem", { name: "Copy", exact: true }), "## Release checklist");
    expect(menu.html).toContain("<h2>Release checklist</h2>");
  });
}

test.describe("touch reply actions", () => {
  test.use({ isMobile: true, hasTouch: true });

  test("copies the whole reply from the selection dialog", async ({ openApp, context }) => {
    const origin = "https://clipboard.example.test";
    await context.grantPermissions(["clipboard-write"], { origin });
    const page = await openApp({ origin, apiOverride: chatItems, viewport: { width: 390, height: 844 } });
    const bar = page.locator("[data-reply-touch-bar]");
    await bar.getByRole("button", { name: "More", exact: true }).tap();
    await page.getByRole("menuitem", { name: "Select text" }).tap();
    const all = await copyAndPaste(page.getByRole("button", { name: "Copy all" }), "## Release checklist");
    expect(all.text).toBe(reply);
    expect(all.html).toContain("<h2>Release checklist</h2>");
  });
});
