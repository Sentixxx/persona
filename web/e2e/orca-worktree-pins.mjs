// Real Agents UI with synthetic HTTP/WebSocket traffic: no user's hub or Orca is contacted (#19323).
// node web/e2e/orca-worktree-pins.mjs <loopback web origin> <artifacts> [Chromium executable]
// Worktrees pinned in Orca come first in the By repo tree, in the server's pin_order, with the pin mark, their repository
// ahead of an unpinned one; an empty pinned worktree stays; unpinning in Orca restores the ordinary order at the next
// catalog read; nothing is written. Wide and phone width, light and dark.
import assert from "node:assert/strict";
import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { chromium } from "playwright-core";

const [web, output, executable] = process.argv.slice(2);
assert(/^http:\/\/(?:127\.0\.0\.1|localhost):\d+$/.test(web ?? "") && output,
  "Provide an owned loopback web origin and an artifact directory");
mkdirSync(output, { recursive: true });
const watchdog = setTimeout(() => { console.error("TIMEOUT Orca worktree pin browser verification (180s)"); process.exit(124); }, 180_000);
const browser = await chromium.launch(executable ? { executablePath: executable } : {});
const results = [];
try {
  for (const width of [1440, 390]) for (const theme of ["light", "dark"]) {
    const tag = `${width}-${theme}`;
    const context = await browser.newContext({ viewport: { width, height: 900 }, hasTouch: width === 390,
      colorScheme: theme, reducedMotion: "reduce", serviceWorkers: "block" });
    await context.addInitScript(({ theme }) => {
      localStorage.setItem("persona.token", "synthetic-orca-pins-token");
      localStorage.setItem("persona.language", "en");
      localStorage.setItem("persona.theme", theme);
      localStorage.setItem("persona.agentGrouping", "repo");
    }, { theme });
    const machine = { id: "example-computer", name: "Example computer", online: true, engine: "orca" };
    const worktree = (name, title, extra = {}) => ({ id: `orca-${name}`, machine_id: machine.id, source: "orca",
      source_id: `trip::/projects/orca/trip/${name}`, title, branch: name, cwd: `/projects/orca/trip/${name}`, project_id: "trip",
      project_name: "Trip planning", project_path: "/projects/trip", workspace_kind: "git", available: true, ...extra });
    let inventory = [
      worktree("main", "main", { source_id: "trip::/projects/trip", cwd: "/projects/trip", is_main: true }),
      worktree("weekend-plan", "weekend-plan", { pin_order: 2 }),
      worktree("next-trip", "next-trip", { pin_order: 1 }),
      worktree("budget", "budget"),
      { id: "paseo-notes", machine_id: machine.id, source: "paseo", source_id: "notes", title: "Notes", cwd: "/projects/notes",
        project_id: "notes", project_name: "Alpha notes", available: true },
    ];
    const session = (id, title, tree, state) => ({ machine_id: machine.id, session_id: id, title, cwd: tree.cwd, space_kind: "orca",
      space_id: tree.source_id, pane_id: `orca:${id}:leaf`, host: "orca", worktree: tree.cwd, repo_root: "/projects/trip",
      branch: tree.branch, state, status: state });
    const sessions = [session("weekend", "Review the weekend plan", inventory[1], "idle"),
      session("itinerary", "Prepare the itinerary", inventory[0], "working")];
    const writes = [], errors = [];
    await context.route("**/*", async (route) => {
      const request = route.request(), url = new URL(request.url());
      if (url.origin !== web) return route.abort();
      if (!url.pathname.startsWith("/api/")) return route.continue();
      if (request.method() !== "GET") writes.push({ method: request.method(), path: url.pathname });
      const data = {
        "/machines": { machines: [machine] }, "/sessions": { sessions },
        "/workspaces": { workspaces: inventory }, "/pins": { spaces: [], sessions: [] },
        "/mutes": { spaces: [], sessions: [] }, "/interactions": { interactions: [] },
        "/assistant": { machine_id: machine.id, conversations: [] }, "/todos": { todos: [] },
        "/agents/sessions": { sessions: [] }, "/managers": { managers: [], default_id: "" },
        "/extensions": { extensions: [] }, "/extensions/ui": { slots: [] },
      };
      return route.fulfill({ json: data[url.pathname.replace(/^\/api\/v1/, "")] ?? {} });
    });
    await context.routeWebSocket("**/api/v1/ws**", (socket) => {
      socket.send(JSON.stringify({ type: "hello", server_version: "synthetic", protocol: 1, features: [], hub_name: "Example hub" }));
      socket.onMessage((raw) => {
        const message = JSON.parse(String(raw));
        if (message.type === "app_ping") socket.send(JSON.stringify({ type: "pong", id: message.id }));
        assert(!/send|resume/.test(String(message.type)), "No Agent action is sent");
      });
    });
    const page = await context.newPage();
    page.setDefaultTimeout(12_000);
    page.on("pageerror", (error) => errors.push(String(error)));
    await page.goto(`${web}/agents`);
    const tree = width === 390 ? page.getByRole("main") : page.locator("aside:visible");
    await tree.getByRole("button", { name: "next-trip", exact: true }).waitFor();
    const order = () => tree.locator("[data-workspace-key]").evaluateAll((elements) => elements.map((el) => JSON.parse(el.dataset.workspaceKey)[4]));
    const id = (name) => inventory.find((w) => w.branch === name)?.source_id;
    // The empty unpinned worktree and the empty Paseo workspace stay hidden (Show empty workspaces is off).
    assert.deepEqual(await order(), [id("next-trip"), id("weekend-plan"), id("main")]);
    assert.equal(await tree.locator('[data-workspace-key] [title="Pinned"]').count(), 2);
    assert.equal(await tree.getByRole("link", { name: /Review the weekend plan/ }).count(), 1);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: join(output, `${tag}-pinned.png`) });
    inventory = inventory.map((w) => ({ ...w, pin_order: undefined }));
    await page.evaluate(() => document.dispatchEvent(new Event("visibilitychange")));
    await page.waitForFunction(() => document.querySelectorAll('[data-workspace-key] [title="Pinned"]').length === 0);
    assert.deepEqual(await order(), [id("main"), id("weekend-plan")]);
    assert.deepEqual(writes, [], "Reading Orca's pins never writes Persona preferences or to Orca");
    assert.deepEqual(errors, []);
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth), false, "No page overflow");
    await page.screenshot({ path: join(output, `${tag}-unpinned.png`) });
    results.push({ tag, passed: true, writes: writes.length });
    await context.close();
    console.log(`PASS Orca worktree pins ${tag}`);
  }
  writeFileSync(join(output, "results.json"), JSON.stringify(results, null, 2));
  console.log("PASS Orca worktree pin browser verification");
} finally {
  await browser.close();
  clearTimeout(watchdog);
}
