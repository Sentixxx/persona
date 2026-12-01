import { AGENT_SESSION, MACHINE, MAIN_SESSION, expect, test } from "./fixtures/mock-hub";

const folder = "/demo/catalogs-for-the-whole-team/reports-and-reference-pages/weather";
const file = "runtime-models.md";
const content = "# Runtime models\n";
const session = { ...AGENT_SESSION, cwd: folder };
const api = `/api/v1/machines/${MACHINE.id}`;

test("a narrow file workbench keeps its toolbar, current folder and file actions reachable", async ({ openApp }) => {
  const page = await openApp();
  await page.addInitScript(() => localStorage.setItem("persona.filesTreeWidth", "192"));
  await page.route("**/api/v1/machines", (route) =>
    route.fulfill({ json: { machines: [{ ...MACHINE, home: "/demo" }] } }),
  );
  await page.route("**/api/v1/sessions", (route) =>
    route.fulfill({ json: { sessions: [MAIN_SESSION, session] } }),
  );
  await page.route(`**/api/v1/sessions/${MACHINE.id}/${session.session_id}`, (route) =>
    route.fulfill({ json: { session } }),
  );
  await page.route(`**${api}/fs?**`, (route) => {
    const path = new URL(route.request().url()).searchParams.get("path");
    return route.fulfill({
      json: { path, entries: path === folder ? [{ name: file, dir: false, size: content.length }] : [], truncated: false },
    });
  });
  await page.route(`**${api}/file?**`, (route) =>
    route.fulfill({
      json: { path: `${folder}/${file}`, name: file, size: content.length, mime: "text/markdown", text: content, next: 0, revision: "r1", truncated: false },
    }),
  );
  await page.routeWebSocket("**/api/v1/ws**", (socket) => {
    socket.send(JSON.stringify({ type: "hello", server_version: "demo", features: ["file_mkdir", "file_write", "upload_dir"] }));
  });

  await page.goto(`/s/${MACHINE.id}/${session.session_id}`);
  await page.getByRole("button", { name: "Files", exact: true }).click();
  await page.getByRole("treeitem").getByRole("button", { name: file, exact: true }).click();

  const workbench = page.getByTestId("file-workbench");
  const tree = workbench.getByTestId("file-workbench-tree");
  const splitter = workbench.getByRole("separator", { name: "Resize file tree" });
  const location = tree.getByLabel("Location", { exact: true });
  const currentFolder = location.locator('button[aria-current="location"]');
  const more = tree.getByRole("button", { name: "More", exact: true });
  await expect(workbench.getByRole("heading", { name: "Runtime models", exact: true })).toBeVisible();

  for (const width of [192, 160]) {
    await test.step(`check the tree at ${width} px`, async () => {
      if (width === 160) await splitter.press("Home");
      await expect(splitter).toHaveAttribute("aria-valuenow", String(width));
      await expect.poll(async () => Math.round((await tree.boundingBox())?.width ?? 0)).toBe(width);

      const overflowingButtons = await tree.evaluate((pane) => {
        const { left, right } = pane.getBoundingClientRect();
        return [...pane.querySelectorAll("header button")].flatMap((button) => {
          const bounds = button.getBoundingClientRect();
          return bounds.width > 0 && (bounds.left < left - 1 || bounds.right > right + 1)
            ? [button.getAttribute("aria-label") || button.textContent?.trim()]
            : [];
        });
      });
      expect(overflowingButtons, "Tree header buttons must fit before the splitter").toEqual([]);
      await expect(tree.locator("header").getByText("Files", { exact: true })).toBeVisible();
      await expect(workbench.getByRole("button", { name: "Close panel", exact: true })).toHaveCount(1);
      await expect(currentFolder).toContainText("weather");
      await expect.poll(async () => {
        const [pathBox, currentBox] = await Promise.all([location.boundingBox(), currentFolder.boundingBox()]);
        return !!pathBox && !!currentBox && currentBox.width > 0 &&
          currentBox.x >= pathBox.x - 1 && currentBox.x + currentBox.width <= pathBox.x + pathBox.width + 1;
      }).toBe(true);
    });
  }

  await more.click();
  await Promise.all([
    page.waitForEvent("filechooser"),
    page.getByRole("menuitem", { name: "Upload files…", exact: true }).click(),
  ]);
  await more.click();
  await expect(page.getByRole("menuitem", { name: "New text file", exact: true })).toBeVisible();
  await page.getByRole("menuitem", { name: "New folder", exact: true }).click();
  await expect(page.getByRole("dialog", { name: "New folder", exact: true })).toContainText("In “weather”.");
});
