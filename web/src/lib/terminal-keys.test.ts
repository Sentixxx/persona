import { describe, expect, it } from "vitest";
import { encodeKey } from "./terminal";
import { KeyBatcher, keyInputsForBytes } from "./terminal-keys";

describe("keys for a terminal read by screen (#19343)", () => {
  it("turns what xterm sends back into text and key names", () => {
    expect(keyInputsForBytes("ls -la")).toEqual([{ text: "ls -la" }]);
    expect(keyInputsForBytes("\r")).toEqual([{ key: "enter" }]);
    expect(keyInputsForBytes("\x7f")).toEqual([{ key: "backspace" }]);
    expect(keyInputsForBytes("\x1b")).toEqual([{ key: "esc" }]);
    expect(keyInputsForBytes("\t")).toEqual([{ key: "tab" }]);
    expect(keyInputsForBytes("\x03")).toEqual([{ key: "ctrl+c" }]);
    expect(keyInputsForBytes("\x15")).toEqual([{ key: "ctrl+u" }]);
    expect(keyInputsForBytes("\x08")).toEqual([{ key: "ctrl+h" }]);
    expect(keyInputsForBytes("\x00")).toEqual([{ key: "ctrl+space" }]);
    expect(keyInputsForBytes("\x1c")).toEqual([{ key: "ctrl+\\" }]);
    expect(keyInputsForBytes("\x1f")).toEqual([{ key: "ctrl+_" }]);
  });

  it("names arrows, function keys and their modifiers as the hub does", () => {
    expect(keyInputsForBytes("\x1b[A")).toEqual([{ key: "up" }]);
    expect(keyInputsForBytes("\x1bOD")).toEqual([{ key: "left" }]); // application cursor keys
    expect(keyInputsForBytes("\x1b[1;5D")).toEqual([{ key: "ctrl+left" }]);
    expect(keyInputsForBytes("\x1b[1;3C")).toEqual([{ key: "alt+right" }]);
    expect(keyInputsForBytes("\x1b[1;2H")).toEqual([{ key: "shift+home" }]);
    expect(keyInputsForBytes("\x1b[3~")).toEqual([{ key: "delete" }]);
    expect(keyInputsForBytes("\x1b[5;5~")).toEqual([{ key: "ctrl+pageup" }]);
    expect(keyInputsForBytes("\x1bOP")).toEqual([{ key: "f1" }]);
    expect(keyInputsForBytes("\x1b[15~")).toEqual([{ key: "f5" }]);
    expect(keyInputsForBytes("\x1b[Z")).toEqual([{ key: "shift+tab" }]);
  });

  it("reads ESC before a character as alt", () => {
    expect(keyInputsForBytes("\x1bb")).toEqual([{ key: "alt+b" }]);
    expect(keyInputsForBytes("\x1bB")).toEqual([{ key: "alt+shift+b" }]);
    expect(keyInputsForBytes("\x1b\r")).toEqual([{ key: "alt+enter" }]);
    expect(keyInputsForBytes("\x1b\x7f")).toEqual([{ key: "alt+backspace" }]);
    expect(keyInputsForBytes("\x1b\x03")).toEqual([{ key: "ctrl+alt+c" }]);
    expect(keyInputsForBytes("\x1b\x1b")).toEqual([{ key: "alt+esc" }]);
    expect(keyInputsForBytes("\x1b[")).toEqual([{ key: "alt+[" }]);
  });

  it("keeps the order of text and keys typed together, and leaves out reports no key stands for", () => {
    expect(keyInputsForBytes("git status\r")).toEqual([{ text: "git status" }, { key: "enter" }]);
    expect(keyInputsForBytes("a\x1b[Ab")).toEqual([{ text: "a" }, { key: "up" }, { text: "b" }]);
    expect(keyInputsForBytes("你好👋🏽")).toEqual([{ text: "你好👋🏽" }]);
    expect(keyInputsForBytes("\x1b[I\x1b[<0;3;4M")).toEqual([]); // focus and mouse reports
  });

  it("gives back every key the key bar encodes", () => {
    for (const name of ["enter", "esc", "tab", "backspace", "up", "down", "left", "right", "home", "end", "delete", "pageup",
      "pagedown", "f1", "f12", "ctrl+c", "ctrl+a", "ctrl+left", "alt+left", "shift+tab", "alt+x", "ctrl+space"]) {
      expect(keyInputsForBytes(encodeKey(name)!), name).toEqual([{ key: name }]);
    }
  });
});

describe("KeyBatcher (Android's, #19343)", () => {
  it("sends text first and the keys after it, what came after a key in the next request", () => {
    const b = new KeyBatcher();
    b.push({ text: "l" });
    b.push({ text: "s" });
    b.push({ key: "enter" });
    b.push({ text: "pwd" });
    b.push({ key: "enter" });
    expect(b.take()).toEqual({ text: "ls", keys: ["enter"] });
    expect(b.take()).toEqual({ text: "pwd", keys: ["enter"] });
    expect(b.take()).toBeNull();
  });

  it("starts with keys when no text is waiting", () => {
    const b = new KeyBatcher();
    b.push({ key: "esc" });
    b.push({ key: "up" });
    b.push({ text: "x" });
    expect(b.take()).toEqual({ text: "", keys: ["esc", "up"] });
    expect(b.size).toBe(1);
    expect(b.take()).toEqual({ text: "x", keys: [] });
  });

  it("takes back text not sent yet on backspace, a whole grapheme at a time", () => {
    const b = new KeyBatcher();
    b.push({ text: "hi👋🏽" });
    b.push({ key: "backspace" });
    expect(b.take()).toEqual({ text: "hi", keys: [] });
    b.push({ text: "a" });
    b.push({ key: "backspace" });
    expect(b.size).toBe(0);
    b.push({ key: "backspace" }); // nothing of ours to take back: it goes to the terminal
    expect(b.take()).toEqual({ text: "", keys: ["backspace"] });
  });

  it("forgets what waits when cleared", () => {
    const b = new KeyBatcher();
    b.push({ text: "rm" });
    b.push({ key: "enter" });
    b.clear();
    expect(b.take()).toBeNull();
  });
});
