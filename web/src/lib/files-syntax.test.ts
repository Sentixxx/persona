import { describe, expect, it } from "vitest";
import { extendStates, languageOf, lexLine, type LexState, type Token } from "./files-syntax";

const kinds = (line: string, tokens: Token[]) => tokens.map((t) => [t.kind, line.slice(t.from, t.to)]);

describe("files-syntax Lua block comments", () => {
  it("lexes inline Lua block comments without swallowing code after ]]", () => {
    const lua = languageOf("init.lua")!;
    const r = lexLine("local x = --[[ inline note ]] 42", lua, null);
    expect(r.state).toBeNull();
    expect(kinds("local x = --[[ inline note ]] 42", r.tokens)).toEqual([
      ["comment", "--[[ inline note ]]"],
      ["number", "42"],
    ]);
  });

  it("carries multi-line Lua block comments across lines until ]]", () => {
    const lua = languageOf("init.lua")!;
    const lines = ["--[[ header", "local inside = 123", "end of comment ]] local after = true"];
    const states: LexState[] = [];
    extendStates(lines, lua, states, lines.length);
    expect(states).toEqual([
      null,
      { kind: "comment", end: "]]" },
      { kind: "comment", end: "]]" },
      null,
    ]);
    expect(kinds(lines[1], lexLine(lines[1], lua, states[1]).tokens)).toEqual([["comment", "local inside = 123"]]);
    expect(kinds(lines[2], lexLine(lines[2], lua, states[2]).tokens)).toEqual([
      ["comment", "end of comment ]]"],
      ["const", "true"],
    ]);
  });

  it("keeps -- and ---[[ as single-line Lua comments", () => {
    const lua = languageOf("init.lua")!;
    expect(lexLine("-- plain comment", lua, null).state).toBeNull();
    expect(lexLine("---[[ disabled block comment", lua, null)).toEqual({
      tokens: [{ from: 0, to: 28, kind: "comment" }],
      state: null,
    });
  });
});
