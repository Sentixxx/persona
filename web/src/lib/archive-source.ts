// Human-readable archive provenance labels for lazy-only UI (SessionInfoDialog, ArchivedNotice, AgentArchives).
// Never import this module from first-screen chunks so its i18n strings stay off FIRST_SCREEN_BUDGET.
import { t } from "../i18n";
import type { ArchiveSource } from "./types";

function clientLabel(client?: string): string {
  const raw = client?.trim().toLowerCase();
  if (!raw) return "";
  if (raw === "web") return t("agents-archives.client_web");
  if (raw === "ios" || raw === "ios-app") return t("agents-archives.client_ios");
  if (raw === "macos" || raw === "macos-app") return t("agents-archives.client_macos");
  if (raw === "watchos" || raw === "watchos-app") return t("agents-archives.client_watchos");
  if (raw === "visionos" || raw === "visionos-app") return t("agents-archives.client_visionos");
  if (raw === "android" || raw === "android-app") return t("agents-archives.client_android");
  if (raw === "harmony" || raw === "harmony-app") return t("agents-archives.client_harmony");
  return client!.trim();
}

function whereLabel(src: ArchiveSource): string {
  const parts = [clientLabel(src.client), src.device?.trim()].filter(Boolean);
  return parts.join(" · ");
}

/** Plain-language description of who or what archived (or restored) an Agent session; "" when unknown. */
export function formatArchiveSource(src?: ArchiveSource): string {
  if (!src?.kind) return "";
  const where = whereLabel(src);
  switch (src.kind) {
    case "user":
      if (src.action === "archive_close") {
        return where ? t("agents-archives.source_user_close_at", { where }) : t("agents-archives.source_user_close");
      }
      if (src.action === "force_archive") {
        return where ? t("agents-archives.source_user_force_at", { where }) : t("agents-archives.source_user_force");
      }
      return where ? t("agents-archives.source_user_at", { where }) : t("agents-archives.source_user");
    case "space_close":
      return where ? t("agents-archives.source_space_close_at", { where }) : t("agents-archives.source_space_close");
    case "assistant":
      return src.tool ? t("agents-archives.source_assistant_tool", { tool: src.tool }) : t("agents-archives.source_assistant");
    case "idle_api":
      if (src.extension) return t("agents-archives.source_idle_extension", { name: src.extension });
      return where ? t("agents-archives.source_idle_at", { where }) : t("agents-archives.source_idle");
    case "auto_closed":
      return t("agents-archives.source_auto_closed");
    case "task_retired":
      return t("agents-archives.source_task_retired");
    case "auto_active":
      return t("agents-archives.source_auto_active");
    default:
      return src.kind;
  }
}
