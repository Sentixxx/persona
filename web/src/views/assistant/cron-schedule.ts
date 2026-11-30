// The Cron schedules the structured editor can represent without losing information. Anything else stays a custom,
// raw expression; this module never rewrites one merely because it opened in the editor.
import { t } from "../../i18n";

export type CronScheduleKind = "daily" | "weekdays" | "weekly" | "monthly";
export type CronSchedule =
  | { kind: "daily" | "weekdays"; time: string }
  | { kind: "weekly"; time: string; weekdays: number[] }
  | { kind: "monthly"; time: string; day: number };

const HHMM = /^([01]\d|2[0-3]):([0-5]\d)$/;
const integer = /^(0|[1-9]\d*)$/;

function fieldNumber(field: string, min: number, max: number): number | null {
  if (!integer.test(field)) return null;
  const value = Number(field);
  return value >= min && value <= max ? value : null;
}

function timeFields(minute: string, hour: string): string | null {
  const m = fieldNumber(minute, 0, 59);
  const h = fieldNumber(hour, 0, 23);
  return m === null || h === null ? null : `${String(h).padStart(2, "0")}:${String(m).padStart(2, "0")}`;
}

/** Compiles one structured rule to the hub's five fields: minute, hour, day of month, month, day of week. */
export function compileCronSchedule(rule: CronSchedule): string {
  const match = HHMM.exec(rule.time);
  if (!match) throw new Error("Cron schedule time must be HH:MM");
  const [, hour, minute] = match;
  switch (rule.kind) {
    case "daily":
      return `${Number(minute)} ${Number(hour)} * * *`;
    case "weekdays":
      return `${Number(minute)} ${Number(hour)} * * 1-5`;
    case "weekly": {
      const days = [...new Set(rule.weekdays)].sort((a, b) => a - b);
      if (!days.length || days.some((day) => !Number.isInteger(day) || day < 1 || day > 7)) {
        throw new Error("A weekly Cron schedule needs days from 1 to 7");
      }
      return `${Number(minute)} ${Number(hour)} * * ${days.join(",")}`;
    }
    case "monthly":
      if (!Number.isInteger(rule.day) || rule.day < 1 || rule.day > 31) throw new Error("A monthly Cron schedule needs a day from 1 to 31");
      return `${Number(minute)} ${Number(hour)} ${rule.day} * *`;
  }
}

/**
 * Reads only canonical five-field rules the compiler emits, plus Sunday written as 0. Ranges, steps, names, aliases,
 * reordered or duplicate day lists and non-canonical numbers remain custom, so opening them cannot normalize them.
 */
export function parseCronSchedule(cron: string): CronSchedule | null {
  const fields = cron.trim().split(/\s+/);
  if (fields.length !== 5) return null;
  const [minute, hour, dayOfMonth, month, dayOfWeek] = fields;
  const time = timeFields(minute, hour);
  if (!time || month !== "*") return null;
  if (dayOfMonth === "*") {
    if (dayOfWeek === "*") return { kind: "daily", time };
    if (dayOfWeek === "1-5") return { kind: "weekdays", time };
    const dayFields = dayOfWeek.split(",");
    const days = dayFields.map((day) => fieldNumber(day === "0" ? "7" : day, 1, 7));
    if (days.some((day) => day === null)) return null;
    const canonical = days as number[];
    if (canonical.some((day, i) => i > 0 && day <= canonical[i - 1])) return null;
    return { kind: "weekly", time, weekdays: canonical };
  }
  if (dayOfWeek !== "*") return null;
  const day = fieldNumber(dayOfMonth, 1, 31);
  return day === null ? null : { kind: "monthly", time, day };
}

/** The structured rule in everyday words, with the same short day names and 24-hour clock as the task list. */
export function cronScheduleSummary(rule: CronSchedule): string {
  const time = rule.time;
  switch (rule.kind) {
    case "daily":
      return t("assistant-taskeditor.cron_summary_daily", { time });
    case "weekdays":
      return t("assistant-taskeditor.cron_summary_weekdays", { time });
    case "monthly":
      return t("assistant-taskeditor.cron_summary_monthly", { day: rule.day, time });
    case "weekly": {
      const names = t("lib-routines.day_names").split(",");
      const days = rule.weekdays.map((day) => names[day - 1]).join(t("lib-routines.day_separator"));
      return t("assistant-taskeditor.cron_summary_weekly", { days, time });
    }
  }
}
