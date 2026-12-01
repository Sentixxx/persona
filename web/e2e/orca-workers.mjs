// Orca's workers in their coordinator's chat (#4575, docs/integrations/orca.md "Mapping"): the node names the
// coordinator Orca reports for each worker as the worker's parent_agent_id, so the hub folds the workers into the
// coordinator's chat as side sessions (#7944): no worker is a row of its own, and the coordinator's header has a
// "Side sessions" button whose panel lists them. --before checks the list as a node before #4575 sent it, the workers
// peers of their coordinator. Checked against the fake hub, with screenshots on a wide window and a phone, light and
// dark.
//
//   MOCK_ORCA_WORKERS=1 MOCK_MANAGERS=0 PORT=18796 python3 scripts/mock/mock_hub.py &      (MOCK_ORCA_WORKERS=before: --before)
//   (cd web && PERSONA_HUB_URL=http://127.0.0.1:18796 npx vite --port 5196 --strictPort &)
//   node web/e2e/orca-workers.mjs http://127.0.0.1:5196 <artifact directory> [--before] [--channel chrome | --executable <chromium>]
//
// Without --channel or --executable it drives Playwright's own Chromium. Prints one line per check and a verdict; exits 1 on a failed
// check and 2 on its three-minute timeout.
import { mkdirSync } from "node:fs";
import { chromium } from "playwright-core";

const args = process.argv.slice(2);
const flag = (name, fallback) => {
  const i = args.indexOf(name);
  return i >= 0 ? args[i + 1] : fallback;
};
const base = (args[0] ?? "").replace(/\/$/, "");
const out = args[1];
const before = args.includes("--before");
const channel = flag("--channel", undefined);
const executablePath = flag("--executable", undefined);
if (!base || !out || out.startsWith("--")) {
  console.error("usage: node web/e2e/orca-workers.mjs <web URL> <artifact directory> [--before] [--channel chrome | --executable <chromium>]");
  process.exit(2);
}
mkdirSync(out, { recursive: true });
const watchdog = setTimeout(() => { console.log("VERDICT TIMEOUT orca workers"); process.exit(2); }, 180_000);

const MID = "macbook";
const COORDINATOR = "c4575000-0000-4000-8000-000000000001";
const WORKERS = ["c4575000-0000-4000-8000-000000000002", "c4575000-0000-4000-8000-000000000003", "c4575000-0000-4000-8000-000000000004"];
const failures = [];
const check = (ok, what, detail = "") => {
  console.log(`${ok ? "ok  " : "FAIL"} ${what}${detail ? `: ${detail}` : ""}`);
  if (!ok) failures.push(what);
};
const hubGet = async (path) => (await fetch(`${base}/api/v1${path}`, { headers: { Authorization: "Bearer mock" }, signal: AbortSignal.timeout(10_000) })).json();

// What the hub lists: the coordinator's rollup counts its three workers as sides, or (before) nothing names a parent.
const rows = (await hubGet("/sessions")).sessions ?? [];
const coordinator = rows.find((s) => s.session_id === COORDINATOR);
const workers = rows.filter((s) => WORKERS.includes(s.session_id));
check(Boolean(coordinator) && workers.length === 3, "the fake hub lists the coordinator and its three workers (MOCK_ORCA_WORKERS)");
if (before) {
  check(workers.every((s) => !s.parent_agent_id && !s.folded_under), "no worker names a parent or folds");
} else {
  check(workers.every((s) => s.folded_as === "side" && s.folded_under === COORDINATOR), "every worker folds into the coordinator as a side",
    workers.map((s) => `${s.folded_as}/${s.folded_under === COORDINATOR}`).join(" "));
  const c = coordinator?.children ?? {};
  check(c.sides === 3 && c.sides_needs_you === 1 && c.sides_working === 1, "the coordinator's rollup counts them", JSON.stringify(c));
}

const browser = await chromium.launch({ headless: true, ...(channel ? { channel } : {}), ...(executablePath ? { executablePath } : {}) });
try {
  for (const { name, theme, viewport, touch } of [
    { name: "wide-light", theme: "light", viewport: { width: 1280, height: 860 } },
    { name: "wide-dark", theme: "dark", viewport: { width: 1280, height: 860 } },
    { name: "phone-light", theme: "light", viewport: { width: 390, height: 844 }, touch: true },
    { name: "phone-dark", theme: "dark", viewport: { width: 390, height: 844 }, touch: true },
  ]) {
    const ctx = await browser.newContext({ viewport, deviceScaleFactor: 2, locale: "en-US", colorScheme: theme, hasTouch: Boolean(touch), isMobile: Boolean(touch) });
    const page = await ctx.newPage();
    const errors = [];
    page.on("pageerror", (e) => errors.push(String(e)));
    await page.goto(`${base}/?token=mock`);
    await page.waitForFunction(() => localStorage.getItem("persona.token"), null, { timeout: 15_000 });
    await page.evaluate((theme) => {
      localStorage.setItem("persona.theme", theme);
      localStorage.setItem("persona.language", "en");
    }, theme);
    // the list: on the phone the Agents page, on a computer the sidebar beside the coordinator's page
    await page.goto(touch ? `${base}/agents` : `${base}/s/${MID}/${COORDINATOR}`);
    const row = (sid) => page.locator(`a[href$="/${sid}"]`);
    await row(COORDINATOR).first().waitFor({ timeout: 20_000 });
    await page.waitForTimeout(1500);
    const shown = [];
    for (const sid of WORKERS) if (await row(sid).count()) shown.push(sid);
    if (before) check(shown.length === 3, `${name}: the workers are rows beside their coordinator`, `${shown.length} of 3`);
    else check(shown.length === 0, `${name}: no worker is a row of its own`, shown.join(" "));
    await row(COORDINATOR).first().scrollIntoViewIfNeeded();
    await page.screenshot({ path: `${out}/${before ? "before" : "after"}-${name}-list.png` });

    if (touch) {
      await row(COORDINATOR).first().click();
      await page.waitForURL(`**/${COORDINATOR}`);
      await page.waitForTimeout(1500);
    }
    const button = page.locator("main header [data-side-sessions]");
    if (before) {
      check((await button.count()) === 0, `${name}: the coordinator has no Side sessions button`);
    } else {
      check((await button.getAttribute("data-side-sessions")) === "3", `${name}: the coordinator's header has Side sessions (3)`);
      await button.click();
      const panel = page.locator('aside[aria-label="Side sessions"]');
      await panel.waitFor({ timeout: 10_000 });
      const pills = panel.getByRole("tab");
      await pills.nth(2).waitFor({ timeout: 10_000 }).catch(() => {});
      const titles = await pills.allTextContents();
      check(titles.length === 3 && ["Checkout form validation", "Payment retries", "Document the retry rules"].every((t) => titles.some((x) => x.includes(t))),
        `${name}: the panel lists the three workers`, titles.join(" | "));
      check(((await pills.nth(0).getAttribute("aria-label")) ?? "").includes("Needs you"), `${name}: the waiting worker comes first`);
      await page.waitForTimeout(500);
      await page.screenshot({ path: `${out}/after-${name}-panel.png` });
    }
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    check(overflow <= 1, `${name}: no sideways scroll`, `${overflow}px`);
    check(errors.length === 0, `${name}: no page errors`, errors.join("; "));
    await ctx.close();
  }
} finally {
  await browser.close();
  clearTimeout(watchdog);
}
console.log(failures.length ? `VERDICT FAIL orca workers (${failures.length})` : "VERDICT PASS orca workers");
process.exit(failures.length ? 1 : 0);
