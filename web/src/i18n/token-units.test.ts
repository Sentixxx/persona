// Token counts read K / M / B in every language (docs/design/DESIGN_SYSTEM.md "Token counts", #19300): a Chinese or
// Japanese string about tokens with 万 / 亿 / 億 in it counts them in the language's own units ("{n} 万 token",
// "每 100 万 token"). Pass the count through formatTokens (lib/tokens.ts) and write the unit as K / M / B instead.
import { readdirSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

const ABOUT_TOKENS = /token|トークン/i;
const LOCAL_UNIT = /[万亿億]/;

describe("token strings use no local units", () => {
  for (const language of ["zh-Hans", "ja"]) {
    it(language, () => {
      const dir = new URL(`./locales/${language}/`, import.meta.url);
      const hits: string[] = [];
      for (const file of readdirSync(dir).filter((f) => f.endsWith(".json"))) {
        const strings: Record<string, unknown> = JSON.parse(readFileSync(new URL(file, dir), "utf8"));
        for (const [key, value] of Object.entries(strings)) {
          if (typeof value === "string" && ABOUT_TOKENS.test(`${key} ${value}`) && LOCAL_UNIT.test(value)) hits.push(`${file} ${key}: ${value}`);
        }
      }
      expect(hits).toEqual([]);
    });
  }
});
