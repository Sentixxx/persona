import { expect, it, vi } from "vitest";

it.each(["en", "zh-Hans", "ja"])("finds the terminal renderer opt-out in Labs in %s", async (lang) => {
  vi.resetModules();
  const { initI18n, t } = await import("../../i18n");
  await initI18n(lang);
  const { searchSettings } = await import("./search");
  const { TERMINAL_LABS_ID } = await import("../../lib/labs-terminal");
  const title = t("settings-labs.terminal_renderer");
  expect(searchSettings(title).groups).toContainEqual(expect.objectContaining({
    tab: "labs",
    anchor: `configuration-${TERMINAL_LABS_ID}-renderer`,
    group: `${t("settings-labs.area_agents")} › ${title}`,
  }));
});
