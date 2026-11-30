import { afterAll, beforeAll, describe, expect, it } from "vitest";
import { initI18n } from "../../i18n";
import { blankTask, taskBody, withRepeat } from "../../lib/routines";
import { compileCronSchedule, cronScheduleSummary, parseCronSchedule, type CronSchedule } from "./cron-schedule";

beforeAll(() => initI18n("zh-Hans"));
afterAll(() => initI18n("zh-Hans"));

const cases: { name: string; rule: CronSchedule; cron: string }[] = [
  { name: "daily", rule: { kind: "daily", time: "09:30" }, cron: "30 9 * * *" },
  { name: "weekdays", rule: { kind: "weekdays", time: "09:30" }, cron: "30 9 * * 1-5" },
  { name: "one weekday", rule: { kind: "weekly", time: "18:05", weekdays: [5] }, cron: "5 18 * * 5" },
  { name: "multiple weekdays", rule: { kind: "weekly", time: "09:30", weekdays: [1, 3, 5] }, cron: "30 9 * * 1,3,5" },
  { name: "monthly day 28", rule: { kind: "monthly", time: "00:00", day: 28 }, cron: "0 0 28 * *" },
  { name: "monthly day 31", rule: { kind: "monthly", time: "23:59", day: 31 }, cron: "59 23 31 * *" },
];

describe("structured Cron schedules", () => {
  it.each(cases)("compiles and parses $name without losing information", ({ rule, cron }) => {
    expect(compileCronSchedule(rule)).toBe(cron);
    expect(parseCronSchedule(cron)).toEqual(rule);
    expect(compileCronSchedule(parseCronSchedule(cron)!)).toBe(cron);
  });

  it("normalizes a new multi-selection and reads Sunday written as 0", () => {
    expect(compileCronSchedule({ kind: "weekly", time: "07:15", weekdays: [7, 3, 1, 3] })).toBe("15 7 * * 1,3,7");
    expect(parseCronSchedule("15 7 * * 0")).toEqual({ kind: "weekly", time: "07:15", weekdays: [7] });
  });

  it.each([
    "*/15 * * * *", "0 9,18 * * *", "0 9 1,15 * *", "0 9 * * 5,1", "0 9 * * 1,1",
    "0 9 * * MON", "@daily", "00 09 * * *", "0 9 * * 1-5/2", "not a cron", "0 9 * *",
  ])("leaves a non-canonical or custom expression to the raw editor: %s", (cron) => {
    expect(parseCronSchedule(cron)).toBeNull();
  });

  it("keeps a custom expression byte-for-byte in an otherwise unchanged save", () => {
    const cron = "*/15 8-18 * * 1,3,5";
    const task = { ...withRepeat(blankTask(), "cron", new Date()), id: "custom", title: "Custom", prompt: "Check", cron };
    expect(parseCronSchedule(cron)).toBeNull();
    expect(taskBody(task, task).cron).toBe(cron);
  });

  it("refuses incomplete structured rules", () => {
    expect(() => compileCronSchedule({ kind: "daily", time: "" })).toThrow("HH:MM");
    expect(() => compileCronSchedule({ kind: "weekly", time: "09:00", weekdays: [] })).toThrow("needs days");
    expect(() => compileCronSchedule({ kind: "monthly", time: "09:00", day: 32 })).toThrow("day from 1 to 31");
  });
});

describe("localized structured Cron summaries", () => {
  it("uses everyday words in en, zh-Hans and ja", async () => {
    const weekly: CronSchedule = { kind: "weekly", time: "09:30", weekdays: [1, 3] };
    const expected = {
      en: ["Every day at 09:30", "Every weekday at 09:30", "Every Mon, Wed at 09:30", "On day 31 of every month at 09:30"],
      "zh-Hans": ["每天 09:30", "每个工作日 09:30", "每周一、三 09:30", "每月 31 日 09:30"],
      ja: ["毎日09:30", "平日09:30", "毎週月・水曜日09:30", "毎月31日09:30"],
    };
    for (const lang of ["en", "zh-Hans", "ja"] as const) {
      await initI18n(lang);
      expect([
        cronScheduleSummary({ kind: "daily", time: "09:30" }),
        cronScheduleSummary({ kind: "weekdays", time: "09:30" }),
        cronScheduleSummary(weekly),
        cronScheduleSummary({ kind: "monthly", time: "09:30", day: 31 }),
      ]).toEqual(expected[lang]);
    }
  });
});
