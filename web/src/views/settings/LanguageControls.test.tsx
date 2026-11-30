// @vitest-environment jsdom
// Settings › Appearance has two distinct language controls: this browser's UI language stays local, while the
// account-wide assistant/hub language uses only GET/PUT /settings/account-language.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

type Call = { path: string; method: string; json?: unknown; resolve: (v: unknown) => void; reject: (e: unknown) => void };
const calls = vi.hoisted(() => [] as Call[]);
const ui = vi.hoisted(() => ({ pref: "system", setPreference: vi.fn() }));

vi.mock("../../i18n", () => ({
  LANG_NAMES: { "zh-Hans": "简体中文", en: "English", ja: "日本語" },
  LANGS: ["zh-Hans", "en", "ja"],
  languagePreference: () => ui.pref,
  setLanguagePreference: (pref: string) => {
    ui.setPreference(pref);
    if (pref === "system") localStorage.removeItem("persona.language");
    else localStorage.setItem("persona.language", pref);
    ui.pref = pref;
  },
  systemLanguage: () => "en",
  t: (key: string) => key,
}));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: { method?: string; json?: unknown }) =>
    new Promise((resolve, reject) => calls.push({ path, method: init?.method ?? "GET", json: init?.json, resolve, reject })),
}));

const { LanguageRow } = await import("./LanguageRow");
const { AccountLanguageRow } = await import("./AccountLanguageRow");

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  calls.length = 0;
  ui.pref = "system";
  ui.setPreference.mockReset();
  localStorage.setItem("persona.language", "en");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
});

function choose(select: HTMLSelectElement, value: string) {
  select.value = value;
  select.dispatchEvent(new Event("change", { bubbles: true }));
}

describe("language controls", () => {
  it("persists the current fallback when no account language has been seeded", async () => {
    act(() => root.render(<AccountLanguageRow />));
    await act(async () => calls[0].resolve({ locale: "zh-Hans", configured: false }));
    const apply = [...host.querySelectorAll<HTMLButtonElement>("button")].find((button) => button.textContent === "language.account_apply")!;
    act(() => apply.click());
    expect(calls.at(-1)).toMatchObject({ path: "/settings/account-language", method: "PUT", json: { locale: "zh-Hans" } });
    await act(async () => calls.at(-1)!.resolve({ locale: "zh-Hans", configured: true }));
    expect(host.textContent).not.toContain("language.account_apply");
  });

  it("keeps the account reply language separate from this browser's UI language", async () => {
    act(() => root.render(<><LanguageRow /><AccountLanguageRow /></>));
    expect(calls[0]).toMatchObject({ path: "/settings/account-language", method: "GET" });
    await act(async () => calls[0].resolve({ locale: "zh-Hans", configured: false }));
    expect(host.textContent).toContain("language.account_unset_hint");

    const account = host.querySelector<HTMLSelectElement>('select[aria-label="language.account_label"]')!;
    act(() => choose(account, "ja"));
    expect(calls.at(-1)).toMatchObject({ path: "/settings/account-language", method: "PUT", json: { locale: "ja" } });
    expect(localStorage.getItem("persona.language")).toBe("en");
    expect(ui.setPreference).not.toHaveBeenCalled();
    await act(async () => calls.at(-1)!.resolve({ locale: "ja", configured: true }));
    expect(account.value).toBe("ja");
    expect(host.textContent).toContain("language.account_hint");
    expect(host.textContent).not.toContain("language.account_unset_hint");

    const browser = host.querySelector<HTMLSelectElement>('select[aria-label="language.label"]')!;
    const before = calls.length;
    act(() => choose(browser, "ja"));
    expect(ui.setPreference).toHaveBeenCalledWith("ja");
    expect(localStorage.getItem("persona.language")).toBe("ja");
    expect(calls).toHaveLength(before); // the UI selector made no account API request
    expect(account.value).toBe("ja");
  });
});
