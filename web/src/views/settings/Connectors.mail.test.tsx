// @vitest-environment jsdom
import { installedMailbox, preloadMailbox } from "../../test/installed-mailbox";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { chooseManager } from "../../lib/manager-choice";
import { Connectors, MailInboxSwitch } from "./Connectors";

vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let fetcher: ReturnType<typeof vi.fn>;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const type = (input: HTMLInputElement, value: string) => act(() => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
});
const posts = () => fetcher.mock.calls.filter(([url, init]) => url === "/api/v1/mail/accounts" && init?.method === "POST");

beforeEach(() => {
  fetcher = vi.fn(async () => ({ ok: true, status: 200, text: async () => JSON.stringify({ accounts: [] }) }));
  vi.stubGlobal("fetch", fetcher);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const openMail = async (port: string) => {
  await preloadMailbox("Settings");
  act(() => root.render(<Connectors open={null} onOpen={() => {}} />));
  await flush();
  const add = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === t("settings-connectors.add_mail"))!;
  expect(add).toBeTruthy();
  act(() => add.click());
  await flush();
  const form = document.querySelector<HTMLFormElement>("[role=dialog] form")!;
  expect(form).toBeTruthy();
  type(form.querySelector<HTMLInputElement>('input[type=email]')!, "me@example.com");
  type(form.querySelector<HTMLInputElement>('input[type=password]')!, "example-app-password");
  type(form.querySelector<HTMLInputElement>('input[placeholder="smtp.example.com"]')!, "smtp.example.com");
  type(form.querySelector<HTMLInputElement>('input[placeholder="465"]')!, port);
  return form;
};

describe.skipIf(!installedMailbox)("mail account SMTP submission (#4879)", () => {
  it.each([["0587", 587, "starttls"], ["587", 587, "starttls"], ["465", 465, "tls"]])("submits %s with its numeric port and connection mode", async (text, port, security) => {
    const form = await openMail(String(text));
    act(() => form.requestSubmit());
    await flush();
    expect(posts()).toHaveLength(1);
    expect(JSON.parse(posts()[0][1].body)).toEqual({ name: "me@example.com", email: "me@example.com", provider: "imap", auth: "password", password: "example-app-password", smtp_host: "smtp.example.com", smtp_port: port, smtp_security: security });
  });

  it("refuses an invalid port without posting, then submits the corrected value", async () => {
    const form = await openMail("abc");
    const input = form.querySelector<HTMLInputElement>('input[placeholder="465"]')!;
    act(() => form.requestSubmit());
    await flush();
    expect(posts()).toHaveLength(0);
    expect(input.getAttribute("aria-invalid")).toBe("true");
    type(input, "465");
    act(() => form.requestSubmit());
    await flush();
    expect(posts()).toHaveLength(1);
    expect(JSON.parse(posts()[0][1].body)).toMatchObject({ smtp_port: 465, smtp_security: "tls" });
  });
});

describe("legacy integration destinations", () => {
  it.each(installedMailbox ? ["mail", "lark"] : ["lark"])("opens the built-in %s section", async (id) => {
    if (id === "mail") await preloadMailbox("Settings");
    act(() => root.render(<Connectors open={id} onOpen={() => {}} />));
    await flush();
    expect(host.querySelector(`[data-settings-group="${id}"]`)).toBeTruthy();
  });

  it("opens one bot dialog on the named manager during desktop rollback", async () => {
    act(() => root.render(<>
      <Connectors open={null} openBeside="feishu-bot@work" onOpen={() => {}} />
      <Connectors open="feishu-bot@work" onOpen={() => {}} />
    </>));
    await flush();
    expect(document.querySelectorAll('[role="dialog"]')).toHaveLength(1);
    expect(fetcher.mock.calls.filter(([url]) => url === "/api/v1/bots/feishu")
      .some(([, init]) => new Headers(init.headers).get("X-Persona-Manager") === "work")).toBe(true);
  });

  it.skipIf(!installedMailbox)("reads and updates the chosen assistant's mail switch", async () => {
    await preloadMailbox("InboxSwitch");
    chooseManager("work");
    try {
      fetcher.mockImplementation(async () => ({ ok: true, text: async () => JSON.stringify({
        connectors: [{ id: "mail", inbox: false }, { id: "mail", manager: "work", inbox: true }],
      }) }));
      act(() => root.render(<MailInboxSwitch />));
      await flush();
      const toggle = host.querySelector<HTMLButtonElement>('[role="switch"]')!;
      expect(toggle?.getAttribute("aria-checked")).toBe("true");
      act(() => toggle.click());
      await flush();
      const write = fetcher.mock.calls.find(([, init]) => init.method === "PUT");
      expect(write && new Headers(write[1].headers).get("X-Persona-Manager")).toBe("work");
    } finally {
      act(() => chooseManager(null));
    }
  });

  it.skipIf(!installedMailbox)("explains the initial mail sync boundary in the account form", async () => {
    await openMail("465");
    const note = document.querySelector('[data-initial-sync-scope="mail"]');
    expect(note?.textContent).toBe(t("settings-connectors.mail_initial_sync"));
    expect(note?.textContent).toContain("40");
    expect(note?.textContent).toContain("7");
  });

  it("keeps legacy Connectors Mail and Lark Gateway views 100% unchanged when v2 props are omitted", async () => {
    if (installedMailbox) {
      await preloadMailbox("Settings");
      await preloadMailbox("InboxSwitch");
    }
    fetcher.mockImplementation(async (url: string) => {
      if (url.includes("/mail/accounts")) {
        return { ok: true, status: 200, text: async () => JSON.stringify({ accounts: [{ id: "m1", email: "alice@example.com", provider: "imap", status: "ok" }] }) };
      }
      if (url.includes("/lark/status")) {
        return { ok: true, status: 200, text: async () => JSON.stringify({ configured: true, connected: true, name: "Team Lark" }) };
      }
      if (url.includes("/lark/accounts")) {
        return { ok: true, status: 200, text: async () => JSON.stringify({ default: 1, accounts: [{ id: 1, name: "Alice", signed_in: true, unread: 2 }] }) };
      }
      if (url.includes("/connectors")) {
        return { ok: true, status: 200, text: async () => JSON.stringify({ connectors: [{ id: "mail", inbox: true }] }) };
      }
      return { ok: true, status: 200, text: async () => JSON.stringify({ bindings: [] }) };
    });

    if (installedMailbox) {
      act(() => root.render(<Connectors open="mail" onOpen={() => {}} />));
      await flush();
      await act(async () => vi.dynamicImportSettled());
      await flush();
      const mailGroup = host.querySelector('[data-settings-group="mail"]')!;
      expect(mailGroup).not.toBeNull();
      // Legacy Mail still has header "+ Add email" button and inline inbox switch + ExternalSourceSettingsEntry.
      expect(mailGroup.textContent).toContain(t("settings-connectors.add_mail"));
      expect(mailGroup.textContent).toContain(t("settings-hubconnector.to_inbox"));
      expect(host.querySelector("[data-external-source-settings]")).not.toBeNull();
    }

    act(() => root.render(<Connectors open="lark" onOpen={() => {}} />));
    await flush();
    await act(async () => vi.dynamicImportSettled());
    await flush();
    const larkGroup = host.querySelector('[data-settings-group="lark"]')!;
    expect(larkGroup).not.toBeNull();
    // Legacy Lark Gateway still has inline status header, local refresh button, expanded 4 USES lines, and ExternalSourceSettingsEntry.
    expect(larkGroup.querySelector(`button[aria-label="${t("settings-connectors.recheck")}"]`)).not.toBeNull();
    expect(larkGroup.textContent).toContain(t("settings-connectors.lark_uses"));
    expect(larkGroup.textContent).toContain(t("settings-connectors.use_inbox_detail"));
    expect(host.querySelector("[data-external-source-settings]")).not.toBeNull();
  });
});
