import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../i18n";
import type { InboxItem } from "./inbox";
import { nowText } from "./inbox-now";

const LANGS = ["en", "zh-Hans", "ja"] as const;
type Lang = (typeof LANGS)[number];
type TimeCase = { name: string; input: { now: string; at: string }; expected: Record<Lang, string> };
const fixture = JSON.parse(readFileSync(join(__dirname, "../../../spec/fixtures/inbox/time.json"), "utf8")) as {
  operation: string;
  time_zone: string;
  cases: TimeCase[];
};

const item: InboxItem = {
  id: "follow-time", source: "chat", kind: "group", account: "chat", account_name: "Team chat", title: "A matter",
  preview: "Latest line", count: 1, tier: "action", now: "waiting",
};
const waitingAt = (lang: Lang, time: string) => ({
  en: `Waiting for a reply · look again ${time}`,
  "zh-Hans": `等对方回复 · ${time} 再看`,
  ja: `相手の返信待ち · ${time}に再確認`,
})[lang];

const savedTZ = process.env.TZ;
beforeAll(() => {
  process.env.TZ = fixture.time_zone;
});
// The shared cases are the language's own format, the same on every machine. Dates follow the system's region when
// its language is the interface's (formatLocale), and Node takes the system language from the machine's LANG: an
// en_AU machine wrote "5 Jan". So the system is pinned here; the regional format has its own case below and in
// relative-time.test.ts / format-cache.test.ts.
beforeEach(() => {
  vi.spyOn(navigator, "languages", "get").mockReturnValue(["en-US"]);
});
afterEach(async () => {
  vi.useRealTimers();
  vi.restoreAllMocks();
  await initI18n("zh-Hans");
});
afterAll(() => {
  if (savedTZ === undefined) delete process.env.TZ;
  else process.env.TZ = savedTZ;
});

describe("follow-up time (shared time.json)", () => {
  it("is the UTC inbox_follow_time contract", () => {
    expect(fixture.operation).toBe("inbox_follow_time");
    expect(fixture.time_zone).toBe("UTC");
  });

  for (const lang of LANGS) {
    describe(lang, () => {
      for (const c of fixture.cases) {
        it(c.name, async () => {
          await initI18n(lang);
          vi.useFakeTimers();
          vi.setSystemTime(new Date(c.input.now));
          const actual = nowText({ ...item, follow: { check_at: c.input.at } });
          expect(actual).toBe(waitingAt(lang, c.expected[lang]));
        });
      }
    });
  }

  it("follows the system's region when its language is the interface's (en-AU)", async () => {
    vi.spyOn(navigator, "languages", "get").mockReturnValue(["en-AU"]);
    await initI18n("en");
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-01-01T12:00:00Z"));
    expect(nowText({ ...item, follow: { check_at: "2026-01-05T09:00:00Z" } })).toBe(waitingAt("en", "5 Jan 09:00"));
  });
});
