// @vitest-environment jsdom
// The Inbox's single keys (lib/inbox-keys.ts) count only where they can't be typing: not in a field, a text area, a
// select or an editable; not with ⌘ / Ctrl / Alt; not while a dialog or a menu is open or an input method composes.
import { afterEach, describe, expect, it } from "vitest";
import { inboxKey, typingIn } from "./inbox-keys";

const press = (key: string, target: EventTarget | null = document.body, over: Partial<KeyboardEvent> = {}) =>
  inboxKey({ key, metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, repeat: false, isComposing: false, keyCode: 0, defaultPrevented: false, target, ...over } as KeyboardEvent);

afterEach(() => {
  document.body.innerHTML = "";
});

describe("the Inbox's single keys", () => {
  it("name what they do, either case of the letter", () => {
    expect(["e", "t", "b", "r", "a", "j", "k"].map((k) => press(k))).toEqual(["done", "todo", "background", "draft", "ask", "next", "previous"]);
    expect(press("?", document.body, { shiftKey: true })).toBe("help");
    expect(press("x")).toBeNull();
    expect(press("Enter")).toBeNull();
  });

  it("are not shortcuts while typing", () => {
    document.body.innerHTML = '<input id="text"><input id="box" type="checkbox"><textarea id="area"></textarea><select id="pick"></select><div id="edit" contenteditable="true"><span id="inside">x</span></div><div contenteditable="false"><span id="off">x</span></div>';
    const el = (id: string) => document.getElementById(id);
    for (const id of ["text", "area", "pick", "edit", "inside"]) {
      expect(typingIn(el(id)), id).toBe(true);
      expect(press("e", el(id)), id).toBeNull();
    }
    expect(press("e", el("box"))).toBe("done");
    expect(press("e", el("off"))).toBe("done");
  });

  it("leave ⌘ / Ctrl / Alt, Shift on a letter, an input method, and a handled key alone", () => {
    expect(press("e", document.body, { metaKey: true })).toBeNull();
    expect(press("e", document.body, { ctrlKey: true })).toBeNull();
    expect(press("e", document.body, { altKey: true })).toBeNull();
    expect(press("E", document.body, { shiftKey: true })).toBeNull();
    expect(press("e", document.body, { isComposing: true })).toBeNull();
    expect(press("e", document.body, { keyCode: 229 })).toBeNull();
    expect(press("e", document.body, { defaultPrevented: true })).toBeNull();
  });

  it("wait while a dialog or a menu is open, but not for one closing", () => {
    document.body.innerHTML = '<div role="menu"></div>';
    expect(press("e")).toBeNull();
    document.body.innerHTML = '<div data-closing><div role="dialog"></div></div>';
    expect(press("e")).toBe("done");
  });

  it("move on while J or K is held, and count the others once per press", () => {
    expect(press("j", document.body, { repeat: true })).toBe("next");
    expect(press("k", document.body, { repeat: true })).toBe("previous");
    expect(press("e", document.body, { repeat: true })).toBeNull();
  });
});
