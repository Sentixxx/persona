// @vitest-environment jsdom
import { act } from "react";
import { flushSync } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { t } from "../../i18n";
import type { SenderOption } from "../../lib/types";
import {
  OutboundSenderPicker,
  useOutboundSenderSelection,
  type OutboundSenderSelection,
} from "./outbound-sender";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const botOption: SenderOption = {
  key: "larkcli:bot",
  label: "Bot",
  detail: "Group: Example Team",
  connector: "larkcli",
  identity: "bot",
  chat_scope: "group",
};

const userOption: SenderOption = {
  key: "ext_personal:user",
  label: "Personal (Example User)",
  detail: "Group: Example Team",
  connector: "ext_personal",
  identity: "user",
  chat_scope: "group",
};

const disabledBotOption: SenderOption = {
  ...botOption,
  disabled: true,
  unavailable_reason: "Bot is not in this group.",
};

let host: HTMLDivElement;
let root: Root;
let latest: OutboundSenderSelection;

function Harness({
  scopeKey = "item-1",
  options,
  defaultSender,
  busy = false,
  loading = false,
  disabled = false,
  variant = "cards",
  compactSingle = true,
  actionTone = "send",
}: {
  scopeKey?: string;
  options?: readonly SenderOption[];
  defaultSender?: string;
  busy?: boolean;
  loading?: boolean;
  disabled?: boolean;
  variant?: "cards" | "chip";
  compactSingle?: boolean;
  actionTone?: "allow" | "send";
}) {
  const selection = useOutboundSenderSelection({ scopeKey, options, defaultSender, busy, loading });
  latest = selection;
  return (
    <OutboundSenderPicker
      selection={selection}
      variant={variant}
      compactSingle={compactSingle}
      actionTone={actionTone}
      disabled={disabled}
    />
  );
}

beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const flush = async () => {
  for (let i = 0; i < 4; i++) await act(async () => { await Promise.resolve(); });
};
const popover = () => document.body.querySelector<HTMLDivElement>("[data-outbound-sender-popover]");
const radios = () => [...document.body.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] [role="radio"]')];
const radioByKey = (key: string) => document.body.querySelector<HTMLButtonElement>(`[role="radio"][data-sender-key="${key}"]`)!;
const keydown = (el: Element, key: string, init: KeyboardEventInit = {}) => act(() => {
  el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true, ...init }));
});

describe("OutboundSenderPicker and useOutboundSenderSelection", () => {
  it("renders null when options are empty and allows legacy default send", () => {
    act(() => root.render(<Harness options={[]} defaultSender="" />));
    expect(host.innerHTML).toBe("");
    expect(latest.hasOptions).toBe(false);
    expect(latest.canSend).toBe(true);
    expect(latest.effectiveSelected).toBeUndefined();
    expect(latest.payload()).toEqual({});
  });

  it("renders a compact non-noisy indicator for a single enabled option matching default with no hint", () => {
    const dmUser: SenderOption = { ...userOption, chat_scope: "owner_dm", detail: "You <-> Example Peer" };
    act(() => root.render(<Harness options={[dmUser]} defaultSender={dmUser.key} />));
    expect(host.querySelector('[role="radiogroup"]')).toBeNull();
    const compact = host.querySelector('[data-outbound-sender="compact"]');
    expect(compact).not.toBeNull();
    expect(compact?.getAttribute("data-sender-key")).toBe(dmUser.key);
    expect(compact?.textContent).toContain(t("chat-interactions.outbound_sender_label"));
    expect(compact?.textContent).toContain(dmUser.label);
    expect(compact?.textContent).toContain(dmUser.detail);
    expect(compact?.querySelector('[data-sender-scope="owner_dm"]')?.textContent).toBe(t("chat-interactions.outbound_scope_owner_dm"));
    expect(latest.canSend).toBe(true);
    expect(latest.effectiveSelected).toBe(dmUser.key);
  });

  it("expands full radiogroup cards when a single option has a hint, is disabled, or has empty defaultSender", () => {
    // 1) Hint present -> expands to show hint.
    const withHint: SenderOption = { ...userOption, hint: "Sent as a new message without quoting." };
    act(() => root.render(<Harness options={[withHint]} defaultSender={withHint.key} />));
    expect(host.querySelector('[role="radiogroup"]')).not.toBeNull();
    expect(host.querySelector("[data-sender-hint]")?.textContent).toBe(withHint.hint);
    expect(latest.canSend).toBe(true);

    // 2) Single disabled option -> expands, shows unavailable_reason, blocks send.
    act(() => root.render(<Harness options={[disabledBotOption]} defaultSender={disabledBotOption.key} />));
    expect(host.querySelector('[role="radiogroup"]')).not.toBeNull();
    expect(host.querySelector("[data-sender-unavailable-reason]")?.textContent).toBe(disabledBotOption.unavailable_reason);
    expect(host.querySelector("[data-sender-status]")?.textContent).toContain(t("chat-interactions.outbound_sender_none_available_send"));
    expect(latest.canSend).toBe(false);
    expect(latest.effectiveSelected).toBeUndefined();
    expect(latest.payload()).toBeNull();

    // 3) Single enabled personal user option with empty defaultSender -> NEVER auto-promotes user.
    act(() => root.render(<Harness options={[userOption]} defaultSender="" />));
    expect(host.querySelector('[role="radiogroup"]')).not.toBeNull();
    expect(radios()[0].getAttribute("aria-checked")).toBe("false");
    expect(host.querySelector("[data-sender-status]")?.textContent).toBe(t("chat-interactions.outbound_sender_pick_send"));
    expect(latest.canSend).toBe(false);
    expect(latest.effectiveSelected).toBeUndefined();
  });

  it("keeps disabled options inspectable, shows owner_dm vs bot_dm badges, and blocks send until enabled option is picked", async () => {
    const dmBot: SenderOption = { ...disabledBotOption, chat_scope: "bot_dm" };
    const dmOwner: SenderOption = { ...userOption, chat_scope: "owner_dm", hint: "Direct chat as you." };
    act(() => root.render(<Harness options={[dmBot, dmOwner]} defaultSender={dmBot.key} />));

    expect(radioByKey(dmBot.key).getAttribute("aria-checked")).toBe("true");
    expect(radioByKey(dmBot.key).getAttribute("aria-disabled")).toBe("true");
    expect(radioByKey(dmBot.key).querySelector('[data-sender-scope="bot_dm"]')?.textContent).toBe(t("chat-interactions.outbound_scope_bot_dm"));
    expect(radioByKey(dmOwner.key).querySelector('[data-sender-scope="owner_dm"]')?.textContent).toBe(t("chat-interactions.outbound_scope_owner_dm"));
    expect(host.querySelector("[data-sender-unavailable-reason]")?.textContent).toBe(dmBot.unavailable_reason);
    expect(host.querySelector("[data-sender-status]")?.textContent).toContain(t("chat-interactions.outbound_sender_pick_available_send"));
    expect(latest.canSend).toBe(false);

    act(() => radioByKey(dmOwner.key).click());
    await flush();
    expect(radioByKey(dmOwner.key).getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector("[data-sender-hint]")?.textContent).toBe("Direct chat as you.");
    expect(latest.canSend).toBe(true);
    expect(latest.effectiveSelected).toBe(dmOwner.key);
  });

  it("clears stale user selection on R1 -> R2 -> R1 option refresh without resurrecting it", async () => {
    const r1 = [botOption, userOption];
    const r2 = [botOption, { ...userOption, disabled: true, unavailable_reason: "Signed out" }];
    act(() => root.render(<Harness options={r1} defaultSender={botOption.key} />));
    act(() => radioByKey(userOption.key).click());
    await flush();
    expect(latest.selectedKey).toBe(userOption.key);

    // Refresh to R2 clears the pick immediately.
    act(() => root.render(<Harness options={r2} defaultSender={botOption.key} />));
    await flush();
    expect(latest.selectedKey).toBe(botOption.key);

    // Returning to R1 must never resurrect the earlier explicit user pick.
    act(() => root.render(<Harness options={r1} defaultSender={botOption.key} />));
    await flush();
    expect(latest.selectedKey).toBe(botOption.key);
    expect(radioByKey(userOption.key).getAttribute("aria-checked")).toBe("false");
  });

  it("supports roving tabIndex and Arrow/Home/End keyboard navigation, and locks when busy", async () => {
    const thirdOption: SenderOption = {
      key: "ext_work:user",
      label: "Work Account",
      connector: "ext_work",
      identity: "user",
      chat_scope: "group",
    };
    const opts = [botOption, userOption, thirdOption];
    act(() => root.render(<Harness options={opts} defaultSender={botOption.key} />));
    expect(radios().map((r) => r.tabIndex)).toEqual([0, -1, -1]);

    act(() => radios()[0].focus());
    keydown(radios()[0], "ArrowDown");
    await flush();
    expect(latest.selectedKey).toBe(userOption.key);
    expect(document.activeElement).toBe(radios()[1]);
    expect(radios().map((r) => r.tabIndex)).toEqual([-1, 0, -1]);

    keydown(radios()[1], "End");
    await flush();
    expect(latest.selectedKey).toBe(thirdOption.key);
    expect(document.activeElement).toBe(radios()[2]);

    keydown(radios()[2], "Home");
    await flush();
    expect(latest.selectedKey).toBe(botOption.key);
    expect(document.activeElement).toBe(radios()[0]);

    keydown(radios()[0], "ArrowLeft");
    await flush();
    expect(latest.selectedKey).toBe(thirdOption.key);
    expect(document.activeElement).toBe(radios()[2]);

    // When busy, fieldset is disabled and clicks / arrow keys do not switch selection.
    act(() => root.render(<Harness options={opts} defaultSender={botOption.key} busy />));
    const fieldset = host.querySelector<HTMLFieldSetElement>('[data-outbound-sender="cards"]')!;
    expect(fieldset.disabled).toBe(true);
    act(() => radios()[0].click());
    keydown(radios()[2], "ArrowDown");
    await flush();
    expect(latest.selectedKey).toBe(thirdOption.key);
  });

  it("rejects malformed options with empty keys fail-closed", async () => {
    const malformed: SenderOption = { key: "", label: "Broken", connector: "ext", identity: "user" };
    act(() => root.render(<Harness options={[malformed, userOption]} defaultSender="" />));
    expect(latest.canSend).toBe(false);
    act(() => radios()[0].click());
    await flush();
    expect(latest.selectedKey).toBe("");
    expect(latest.canSend).toBe(false);
  });

  it("blocks send and locks picker while loading during initial fetch and refresh, then unlocks cleanly", async () => {
    // Initial load (options empty, loading true) -> cannot bypass enforcement.
    act(() => root.render(<Harness options={[]} defaultSender="" loading />));
    expect(latest.loading).toBe(true);
    expect(latest.canSend).toBe(false);
    expect(latest.effectiveSelected).toBeUndefined();
    expect(latest.payload()).toBeNull();

    // Resolves with legacy empty options -> unlocks default send.
    act(() => root.render(<Harness options={[]} defaultSender="" loading={false} />));
    expect(latest.canSend).toBe(true);
    expect(latest.payload()).toEqual({});

    // Refresh while existing options remain visible -> disables fieldset, blocks send and clicks.
    const opts = [botOption, userOption];
    act(() => root.render(<Harness options={opts} defaultSender={botOption.key} loading />));
    expect(latest.canSend).toBe(false);
    expect(latest.effectiveSelected).toBeUndefined();
    expect(latest.payload()).toBeNull();
    expect(host.querySelector<HTMLFieldSetElement>('[data-outbound-sender="cards"]')?.disabled).toBe(true);
    act(() => radioByKey(userOption.key).click());
    await flush();
    expect(latest.selectedKey).toBe(botOption.key);

    // Refresh completes -> unlocks with valid enabled selection.
    act(() => root.render(<Harness options={opts} defaultSender={botOption.key} loading={false} />));
    expect(latest.canSend).toBe(true);
    expect(latest.effectiveSelected).toBe(botOption.key);
    expect(latest.payload()).toEqual({ selected_sender: botOption.key });
  });

  it("keeps the radiogroup mounted and preserves focus when picking a single option whose defaultSender is empty", async () => {
    act(() => root.render(<Harness options={[userOption]} defaultSender="" compactSingle />));
    const radio = radioByKey(userOption.key);
    act(() => {
      radio.focus();
      radio.click();
    });
    await flush();
    expect(host.querySelector('[role="radiogroup"]')).not.toBeNull();
    expect(host.querySelector('[data-outbound-sender="compact"]')).toBeNull();
    expect(radioByKey(userOption.key).getAttribute("aria-checked")).toBe("true");
    expect(document.activeElement).toBe(radioByKey(userOption.key));
    expect(latest.canSend).toBe(true);
    expect(latest.effectiveSelected).toBe(userOption.key);
  });

  it("resets explicit selection synchronously across R1 -> R2 -> R1 without relying on passive effects", () => {
    const r1 = [botOption, userOption];
    const r2 = [botOption, { ...userOption, disabled: true, unavailable_reason: "Signed out" }];
    act(() => root.render(<Harness options={r1} defaultSender={botOption.key} />));
    act(() => radioByKey(userOption.key).click());
    expect(latest.selectedKey).toBe(userOption.key);

    // Synchronous R2 commit followed immediately by R1 commit without flushing passive effects between them.
    act(() => {
      flushSync(() => root.render(<Harness options={r2} defaultSender={botOption.key} />));
      flushSync(() => root.render(<Harness options={r1} defaultSender={botOption.key} />));
    });
    expect(latest.selectedKey).toBe(botOption.key);
    expect(radioByKey(userOption.key).getAttribute("aria-checked")).toBe("false");
  });

  it("variant='chip' applies progressive disclosure for 0, 1-default, hint, disabled, and empty-default options", () => {
    // 0 options -> null
    act(() => root.render(<Harness variant="chip" options={[]} defaultSender="" />));
    expect(host.innerHTML).toBe("");

    // Single enabled option matching default with no hint -> quiet static pill (no button/popover)
    const dmUser: SenderOption = { ...userOption, chat_scope: "owner_dm" };
    act(() => root.render(<Harness variant="chip" options={[dmUser]} defaultSender={dmUser.key} />));
    const staticPill = host.querySelector('[data-outbound-sender="chip-static"]');
    expect(staticPill).not.toBeNull();
    expect(staticPill?.textContent).toContain(dmUser.label);
    expect(staticPill?.querySelector('[data-sender-scope="owner_dm"]')?.textContent).toBe(t("chat-interactions.outbound_scope_owner_dm"));
    expect(host.querySelector('[data-outbound-sender="chip"]')).toBeNull();
    expect(host.querySelector("[data-outbound-sender-popover]")).toBeNull();

    // Single option with hint -> interactive chip showing inline hint
    const withHint: SenderOption = { ...userOption, hint: "Sent as a new message." };
    act(() => root.render(<Harness variant="chip" options={[withHint]} defaultSender={withHint.key} />));
    expect(host.querySelector('[data-outbound-sender="chip"]')).not.toBeNull();
    expect(host.querySelector("[data-sender-hint]")?.textContent).toBe(withHint.hint);

    // Single disabled option -> interactive chip showing unavailable reason and blocking send
    act(() => root.render(<Harness variant="chip" options={[disabledBotOption]} defaultSender={disabledBotOption.key} />));
    expect(host.querySelector('[data-outbound-sender="chip"]')).not.toBeNull();
    expect(host.querySelector("[data-sender-unavailable-reason]")?.textContent).toBe(disabledBotOption.unavailable_reason);
    expect(latest.canSend).toBe(false);

    // Single enabled personal option with empty defaultSender -> NEVER auto-promotes user
    act(() => root.render(<Harness variant="chip" options={[userOption]} defaultSender="" />));
    const chip = host.querySelector<HTMLButtonElement>('[data-outbound-sender="chip"]')!;
    expect(chip).not.toBeNull();
    expect(chip.textContent).toContain(t("chat-interactions.outbound_sender_choose"));
    expect(latest.selectedKey).toBe("");
    expect(latest.canSend).toBe(false);
  });

  it("variant='chip' opens anchored radiogroup popover, supports keyboard nav, keeps disabled inspectable, and closes on Escape / outside-click restoring focus", async () => {
    const dmBot: SenderOption = { ...disabledBotOption, chat_scope: "bot_dm" };
    const dmOwner: SenderOption = { ...userOption, chat_scope: "owner_dm", hint: "Direct chat as you." };
    act(() => root.render(<Harness variant="chip" options={[dmBot, dmOwner]} defaultSender={dmBot.key} />));

    const trigger = () => host.querySelector<HTMLButtonElement>('[data-outbound-sender="chip"]')!;
    expect(trigger().getAttribute("aria-expanded")).toBe("false");
    expect(trigger().querySelector('[data-sender-scope="bot_dm"]')?.textContent).toBe(t("chat-interactions.outbound_scope_bot_dm"));
    expect(popover()).toBeNull();

    // Open via click -> popover portals to document.body and focuses active radio
    act(() => trigger().click());
    await flush();
    expect(trigger().getAttribute("aria-expanded")).toBe("true");
    expect(popover()).not.toBeNull();
    expect(popover()?.parentElement).toBe(document.body);
    expect(host.querySelector("[data-outbound-sender-popover]")).toBeNull();
    expect(document.activeElement).toBe(radios()[0]);

    // Pointerdown / focusin / click on disabled option inside portaled popover keeps it open with unavailable_reason visible
    act(() => {
      radioByKey(dmBot.key).dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
      radioByKey(dmBot.key).dispatchEvent(new FocusEvent("focusin", { bubbles: true }));
      radioByKey(dmBot.key).click();
    });
    await flush();
    expect(popover()).not.toBeNull();
    expect(popover()?.querySelector("[data-sender-unavailable-reason]")?.textContent).toBe(dmBot.unavailable_reason);
    expect(latest.canSend).toBe(false);

    // ArrowDown moves selection & focus inside radiogroup without closing popover
    keydown(radios()[0], "ArrowDown");
    await flush();
    expect(latest.selectedKey).toBe(dmOwner.key);
    expect(document.activeElement).toBe(radios()[1]);
    expect(popover()).not.toBeNull();
    expect(popover()?.querySelector("[data-sender-hint]")?.textContent).toBe("Direct chat as you.");

    // Escape during IME composition or when already defaultPrevented does NOT close popover
    act(() => {
      const comp = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true, isComposing: true });
      radios()[1].dispatchEvent(comp);
      const prev = new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true });
      prev.preventDefault();
      radios()[1].dispatchEvent(prev);
    });
    await flush();
    expect(popover()).not.toBeNull();

    // Escape closes popover (stopping propagation to enclosing dialogs) and restores focus to trigger
    let leakedEscape = false;
    const parentEsc = () => { leakedEscape = true; };
    window.addEventListener("keydown", parentEsc);
    keydown(radios()[1], "Escape");
    await flush();
    window.removeEventListener("keydown", parentEsc);
    expect(popover()).toBeNull();
    expect(trigger().getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(trigger());
    expect(leakedEscape).toBe(false);

    // ArrowDown on closed trigger opens popover again
    keydown(trigger(), "ArrowDown");
    await flush();
    expect(popover()).not.toBeNull();

    // Outside click on non-focusable body closes popover and restores focus to trigger
    act(() => {
      document.body.dispatchEvent(new MouseEvent("mousedown", { bubbles: true }));
    });
    await flush();
    expect(popover()).toBeNull();
    expect(document.activeElement).toBe(trigger());

    // Re-open and click an enabled option -> selects, closes popover, and restores focus to trigger
    act(() => trigger().click());
    await flush();
    act(() => radioByKey(dmOwner.key).click());
    await flush();
    expect(popover()).toBeNull();
    expect(document.activeElement).toBe(trigger());
    expect(latest.selectedKey).toBe(dmOwner.key);
    expect(latest.canSend).toBe(true);
  });

  it("variant='chip' portals with fixed positioning, flips below near viewport top, and clamps horizontally on narrow screens", async () => {
    const origW = window.innerWidth;
    const origH = window.innerHeight;
    const origClientW = Object.getOwnPropertyDescriptor(document.documentElement, "clientWidth");
    const setViewport = (w: number, h: number) => {
      Object.defineProperty(window, "innerWidth", { value: w, configurable: true });
      Object.defineProperty(window, "innerHeight", { value: h, configurable: true });
      Object.defineProperty(document.documentElement, "clientWidth", { value: w, configurable: true });
    };
    try {
      setViewport(1024, 600);
      act(() => root.render(<Harness variant="chip" options={[botOption, userOption]} defaultSender={botOption.key} />));
      const trigger = host.querySelector<HTMLButtonElement>('[data-outbound-sender="chip"]')!;

      // Near top of viewport -> flips below trigger instead of clipping above y=0
      trigger.getBoundingClientRect = () => ({ left: 40, right: 180, top: 16, bottom: 44, width: 140, height: 28, x: 40, y: 16, toJSON: () => ({}) });
      act(() => trigger.click());
      await flush();
      const popTop = popover()!;
      expect(popTop).not.toBeNull();
      expect(popTop.className).toContain("fixed");
      expect(parseFloat(popTop.style.top)).toBeGreaterThanOrEqual(44);
      expect(parseFloat(popTop.style.left)).toBe(40);

      // Near bottom on narrow 320px viewport -> opens above trigger and clamps horizontally inside [8, 312]
      setViewport(320, 600);
      trigger.getBoundingClientRect = () => ({ left: 180, right: 310, top: 540, bottom: 568, width: 130, height: 28, x: 180, y: 540, toJSON: () => ({}) });
      act(() => { window.dispatchEvent(new Event("resize")); });
      await flush();
      const left = parseFloat(popTop.style.left);
      const width = parseFloat(popTop.style.width);
      const top = parseFloat(popTop.style.top);
      expect(top).toBeLessThan(540);
      expect(top).toBeGreaterThanOrEqual(8);
      expect(left).toBeGreaterThanOrEqual(8);
      expect(left + width).toBeLessThanOrEqual(312);
    } finally {
      Object.defineProperty(window, "innerWidth", { value: origW, configurable: true });
      Object.defineProperty(window, "innerHeight", { value: origH, configurable: true });
      if (origClientW) Object.defineProperty(document.documentElement, "clientWidth", origClientW);
      else delete (document.documentElement as unknown as { clientWidth?: number }).clientWidth;
    }
  });

  it("variant='chip' locks trigger and closes popover when loading, busy, or disabled", async () => {
    const opts = [botOption, userOption];
    act(() => root.render(<Harness variant="chip" options={opts} defaultSender={botOption.key} />));
    const trigger = () => host.querySelector<HTMLButtonElement>('[data-outbound-sender="chip"]')!;
    act(() => trigger().click());
    await flush();
    expect(popover()).not.toBeNull();

    // Flip loading=true -> popover closes and trigger disables
    act(() => root.render(<Harness variant="chip" options={opts} defaultSender={botOption.key} loading />));
    expect(popover()).toBeNull();
    expect(trigger().disabled).toBe(true);
    expect(latest.canSend).toBe(false);

    // External disabled prop (e.g. submitting) also locks trigger
    act(() => root.render(<Harness variant="chip" options={opts} defaultSender={botOption.key} disabled />));
    expect(trigger().disabled).toBe(true);
  });
});
