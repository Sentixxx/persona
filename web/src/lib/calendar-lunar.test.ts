// The Chinese calendar's day beside a day of the to-dos' calendar (#18857, lib/calendar-lunar.ts): the lunar day's name,
// the lunar month's on its first day, none without the browser's Chinese calendar.
import { describe, expect, it } from "vitest";
import { chineseCalendar, lunarDay, lunarDayName, type LunarFormatter } from "./calendar-lunar";

const parts = (month: string, day: string): LunarFormatter => ({
  formatToParts: () => [
    { type: "month", value: month },
    { type: "day", value: day },
    { type: "literal", value: "日" }, // i18n-ignore: the Chinese calendar's output
  ],
});

describe("the Chinese calendar's days", () => {
  it("names the days of a lunar month", () => {
    expect([1, 2, 9, 10, 11, 15, 19, 20, 21, 29, 30].map(lunarDayName)).toEqual(
      ["初一", "初二", "初九", "初十", "十一", "十五", "十九", "二十", "廿一", "廿九", "三十"], // i18n-ignore: the Chinese calendar's days
    );
    expect([0, 31, 1.5, Number.NaN].map(lunarDayName)).toEqual([undefined, undefined, undefined, undefined]);
  });

  it("the first of a lunar month shows the month's name", () => {
    expect(lunarDay(Date.now(), parts("腊月", "1"))).toBe("腊月"); // i18n-ignore: the Chinese calendar's month
    expect(lunarDay(Date.now(), parts("闰六月", "1"))).toBe("闰六月"); // i18n-ignore: the Chinese calendar's month
    expect(lunarDay(Date.now(), parts("十月", "23"))).toBe("廿三"); // i18n-ignore: the Chinese calendar's day
  });

  it("from the browser's own Chinese calendar", () => {
    const f = chineseCalendar();
    if (!f) return; // a runtime without ICU's Chinese calendar: nothing to compare
    // 2027-01-08 is the first of the twelfth month; 2026-12-01 its tenth's 23rd; 2026-02-17 the new year
    expect(lunarDay(new Date(2027, 0, 8).getTime(), f)).toBe("腊月"); // i18n-ignore: the Chinese calendar's month
    expect(lunarDay(new Date(2026, 11, 1).getTime(), f)).toBe("廿三"); // i18n-ignore: the Chinese calendar's day
    expect(lunarDay(new Date(2026, 1, 17).getTime(), f)).toBe("正月"); // i18n-ignore: the Chinese calendar's month
  });

  it("a browser without it shows none", () => {
    const gregorian = () => new Intl.DateTimeFormat("en-US", { month: "long", day: "numeric" });
    expect(chineseCalendar(gregorian)).toBeNull();
    expect(chineseCalendar(() => { throw new RangeError("no calendar"); })).toBeNull();
    expect(lunarDay(Date.now(), null)).toBeUndefined();
  });
});
