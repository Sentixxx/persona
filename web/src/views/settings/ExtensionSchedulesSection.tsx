import { formatDate, t } from "../../i18n";
import type { ExtensionScheduleView } from "../../lib/extension-schedules-wire";
import { DisclosureRow } from "./integrations/primitives";
import { Row, SettingsHint } from "./SettingsParts";

/** Format a UTC offset expressed as minutes east of UTC as the server's short zone label shape: `GMT+8`,
 *  `GMT-5`, `GMT+5:30` and `GMT+0` for UTC. The same shape the server's `scheduleZoneLabel` writes into
 *  `next_text`, so the older-hub fallback carries the same kind of unambiguous zone marker. */
export function scheduleGmtLabel(eastMinutes: number): string {
  const sign = eastMinutes < 0 ? "-" : "+";
  const abs = Math.abs(eastMinutes);
  const hours = Math.floor(abs / 60);
  const minutes = abs % 60;
  return minutes === 0 ? `GMT${sign}${hours}` : `GMT${sign}${hours}:${String(minutes).padStart(2, "0")}`;
}

/** The short GMT label for an instant in the device/run-time zone (DST-aware via the date's own offset). Used only
 *  by the older-hub fallback, so it labels the zone the fallback formatted in (the viewer's device zone), never the
 *  extension owner's zone. */
function deviceGmtLabel(at: Date): string {
  // getTimezoneOffset() is minutes west of UTC for the runtime/device zone at that instant.
  return scheduleGmtLabel(-at.getTimezoneOffset());
}

/** The next-run segment of an Automatic runs row (#13402; controller re-plan after round 3). When the hub sends the
 *  server-worded `next_text` (slice T13402-10b: the next phrase written in the owner's time zone and the request
 *  language with a GMT offset label) it is shown verbatim. The client never derives the owner zone — no store
 *  assistant timezone and no manager-scoped `/assistant` read — so opening a Work extension while Home stays the
 *  current profile, a rejected read, a mismatched manager answer or a missing timezone can never present another
 *  assistant's zone as the owner's. Only an older hub that sends `next_run` without `next_text` falls back to
 *  formatting the RFC 3339 UTC instant in the device zone (the page formatter's default zone) with an explicit GMT
 *  label, so the zone actually used is named. */
function scheduleNextSegment(s: ExtensionScheduleView): string | undefined {
  const nextText = s.next_text?.trim();
  if (nextText) return nextText;
  if (!s.next_run) return undefined;
  const at = new Date(s.next_run);
  if (Number.isNaN(at.getTime())) return undefined;
  const when = formatDate(s.next_run, {
    month: "short", day: "numeric", hour: "2-digit", minute: "2-digit",
  });
  return t("settings-extensions.schedule_next", { time: `${when} ${deviceGmtLabel(at)}` });
}

/** The second line of an Automatic runs row (#13402): the server's rule words, the server-computed off/held word
 *  when the job is not runnable, the next-run phrase (the server `next_text` verbatim, or the labelled device-zone
 *  fallback for an older hub) and the newest run's status words in the UI language. The client never formats the
 *  rule, computes the state, maps the status enum or derives the owner zone; absent optional fields simply leave a
 *  segment out (an on job before its first run has no last run; a live lease or an unavailable skip may carry no
 *  status text). */
function scheduleRowHint(s: ExtensionScheduleView): string {
  const parts = [s.rule_text];
  if (s.state === "off") parts.push(t("settings-extensions.schedule_off"));
  else if (s.state === "held") parts.push(t("settings-extensions.schedule_held"));
  const next = scheduleNextSegment(s);
  if (next) parts.push(next);
  if (s.last_run?.status_text) parts.push(t("settings-extensions.schedule_last", { status: s.last_run.status_text }));
  return parts.join(" · ");
}

/** Automatic runs (#13402): one row per job of the extension's full manifest, including switched-off jobs, right
 *  after the Contributions list whose per-job switches are the `schedules/<id>` contribution toggles above. The
 *  section is omitted entirely when the details answer has no `schedules` field (an older hub/manager). Time words
 *  are the server's `next_text`; the only client formatting is the explicitly labelled device-zone fallback for a
 *  hub that predates `next_text`. */
export function ExtensionSchedulesSection({ schedules }: { schedules?: ExtensionScheduleView[] }) {
  if (!schedules?.length) return null;
  return (
    <DisclosureRow icon="clock" anchor="schedules" title={t("settings-extensions.schedules_title")} defaultOpen>
      <div className="divide-y divide-line">
        {schedules.map((s) => (
          <Row key={s.id} label={s.title} hint={scheduleRowHint(s)} wrapHint />
        ))}
        <SettingsHint>{t("settings-extensions.schedules_footer")}</SettingsHint>
      </div>
    </DisclosureRow>
  );
}
