import { useEffect, useId, useState, type KeyboardEvent } from "react";
import { t } from "../../i18n";
import type { Interaction, SenderOption } from "../../lib/types";
import { cx } from "../../ui/atoms";

export interface PermissionSenderOptions {
  busy?: boolean;
}

function senderOptionsSignature(options: readonly SenderOption[]): string {
  if (!options.length) return "";
  return JSON.stringify(
    options.map((o) => [
      o.key,
      o.label,
      o.detail ?? "",
      o.connector,
      o.identity,
      o.chat_scope ?? "",
      Boolean(o.disabled),
      o.unavailable_reason ?? "",
      o.hint ?? "",
    ]),
  );
}

function scopeCueLabel(scope: SenderOption["chat_scope"]): string {
  if (scope === "owner_dm") return t("chat-interactions.outbound_scope_owner_dm");
  if (scope === "bot_dm") return t("chat-interactions.outbound_scope_bot_dm");
  return "";
}

/** In-card single-select sender switcher for manager-prepared outbound approval cards.
 *  Strictly honors server `default_sender` (never auto-promotes an empty or invalid default to a user option),
 *  keeps disabled options inspectable so their `unavailable_reason` is shown while blocking Allow and Enter,
 *  and exposes a monotonic review token so changing sender immediately cancels any open confirmation. */
export function usePermissionSender(ix: Interaction, options: PermissionSenderOptions = {}) {
  const { busy = false } = options;
  const list = ix.sender_options ?? [];
  const hasOptions = list.length > 0;
  const defaultKey = hasOptions && ix.default_sender && list.some((o) => o.key === ix.default_sender)
    ? ix.default_sender
    : "";
  const resetKey = hasOptions
    ? `${ix.id}\0${ix.created_at ?? ""}\0${defaultKey}\0${senderOptionsSignature(list)}`
    : "";
  const [picked, setPicked] = useState<{ resetKey: string; key: string; version: number } | null>(null);
  const labelId = useId();

  useEffect(() => {
    if (picked && picked.resetKey !== resetKey) setPicked(null);
  }, [picked, resetKey]);

  const activePick = picked && picked.resetKey === resetKey ? picked : null;
  const selectedKey = !hasOptions
    ? ""
    : activePick && activePick.key && list.some((o) => o.key === activePick.key)
      ? activePick.key
      : defaultKey;
  const selectedIndex = hasOptions && selectedKey ? list.findIndex((o) => o.key === selectedKey) : -1;
  const selected = selectedIndex >= 0 ? list[selectedIndex] : undefined;
  const hasEnabled = hasOptions && list.some((o) => Boolean(o.key) && !o.disabled);
  const canAllow = !hasOptions || Boolean(selected && selected.key && !selected.disabled);
  const focusIndex = selectedIndex >= 0 ? selectedIndex : 0;

  const select = (key: string) => {
    if (busy || !hasOptions || !key || !list.some((o) => o.key === key)) return;
    if (key === selectedKey) return;
    setPicked((prev) => ({
      resetKey,
      key,
      version: (prev && prev.resetKey === resetKey ? prev.version : 0) + 1,
    }));
  };

  const onGroupKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (busy || !hasOptions || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
    if (e.currentTarget.closest("fieldset[disabled]")) return;
    const count = list.length;
    const focusedAttr = (e.target instanceof Element ? e.target.closest<HTMLElement>("[data-sender-option]") : null)?.getAttribute("data-sender-option");
    const focusedIdx = focusedAttr !== null && focusedAttr !== undefined ? Number(focusedAttr) : -1;
    const anchor = selectedIndex >= 0
      ? (Number.isInteger(focusedIdx) && focusedIdx >= 0 && focusedIdx < count ? focusedIdx : selectedIndex)
      : -1;
    let next: number | undefined;
    if (e.key === "ArrowDown" || e.key === "ArrowRight") {
      next = anchor < 0 ? 0 : (anchor + 1) % count;
    } else if (e.key === "ArrowUp" || e.key === "ArrowLeft") {
      next = anchor < 0 ? count - 1 : (anchor - 1 + count) % count;
    } else if (e.key === "Home") {
      next = 0;
    } else if (e.key === "End") {
      next = count - 1;
    }
    if (next === undefined) return;
    e.preventDefault();
    e.stopPropagation();
    select(list[next].key);
    e.currentTarget.querySelector<HTMLElement>(`[data-sender-option="${next}"]`)?.focus();
  };

  const payload = (): { selected_sender?: string } | null => {
    if (!hasOptions) return {};
    if (!canAllow || !selected || !selected.key) return null;
    return { selected_sender: selected.key };
  };

  const hintText = selected?.hint?.trim() ?? "";
  const unavailableReason = selected?.unavailable_reason?.trim() ?? "";
  const picker = !hasOptions ? null : (
    <fieldset disabled={busy} className="mt-2 flex min-w-0 flex-col gap-1.5" data-permission-sender>
      <div id={labelId} className="text-xs font-medium text-ink-3">
        {t("chat-interactions.outbound_sender_label")}
      </div>
      <div
        role="radiogroup"
        aria-labelledby={labelId}
        onKeyDown={onGroupKeyDown}
        className="flex flex-col gap-1"
      >
        {list.map((opt, i) => {
          const isSelected = Boolean(opt.key) && opt.key === selectedKey;
          const isDisabled = Boolean(opt.disabled);
          const scopeCue = scopeCueLabel(opt.chat_scope);
          return (
            <button
              key={opt.key || i}
              type="button"
              role="radio"
              aria-checked={isSelected}
              aria-disabled={isDisabled || undefined}
              tabIndex={i === focusIndex ? 0 : -1}
              data-sender-option={i}
              data-sender-key={opt.key}
              onClick={() => select(opt.key)}
              className={cx(
                "touch-hit flex w-full items-start gap-2 rounded-control px-2.5 py-1.5 text-left transition-colors",
                isSelected
                  ? isDisabled
                    ? "bg-inset text-ink-2 shadow-hairline ring-1 ring-line-strong"
                    : "bg-field text-ink shadow-hairline ring-1 ring-accent"
                  : isDisabled
                    ? "bg-inset text-ink-3 opacity-70 hover:bg-hover"
                    : "bg-surface text-ink-2 shadow-hairline hover:bg-hover",
              )}
            >
              <span
                aria-hidden
                className={cx(
                  "mt-0.5 flex size-4 shrink-0 items-center justify-center rounded-full transition-colors",
                  isSelected
                    ? isDisabled
                      ? "bg-ink-3 text-surface"
                      : "bg-ink text-canvas"
                    : "shadow-btn",
                )}
              >
                {isSelected && <span className="size-1.5 rounded-full bg-current" />}
              </span>
              <span className="min-w-0 flex-1">
                <span className="flex flex-wrap items-center gap-1.5">
                  <span className={cx("text-meta leading-snug font-medium", isDisabled ? "text-ink-3" : isSelected ? "text-ink" : "text-ink-2")}>
                    {opt.label}
                  </span>
                  {scopeCue && (
                    <span
                      data-sender-scope={opt.chat_scope}
                      className={cx(
                        "rounded-chip px-1.5 py-0.5 text-submeta font-medium whitespace-nowrap",
                        opt.chat_scope === "owner_dm"
                          ? "bg-accent-tint text-accent-ink"
                          : "bg-inset text-ink-2 shadow-hairline",
                      )}
                    >
                      {scopeCue}
                    </span>
                  )}
                  {isDisabled && (
                    <span
                      data-sender-unavailable-badge
                      className="rounded-chip bg-inset px-1.5 py-0.5 text-submeta font-medium whitespace-nowrap text-attention shadow-hairline"
                    >
                      {t("chat-interactions.outbound_sender_unavailable")}
                    </span>
                  )}
                </span>
                {opt.detail && (
                  <span className={cx("mt-0.5 block text-label leading-snug", isDisabled ? "text-ink-3" : "text-ink-2")}>
                    {opt.detail}
                  </span>
                )}
              </span>
            </button>
          );
        })}
      </div>
      {!selected && (
        <div role="status" data-sender-status className="rounded-control bg-inset px-2.5 py-1.5 text-xs leading-snug text-attention shadow-hairline">
          {t(hasEnabled ? "chat-interactions.outbound_sender_pick_required" : "chat-interactions.outbound_sender_none_available")}
        </div>
      )}
      {selected?.disabled && (
        <div role="status" data-sender-status className="flex flex-col gap-0.5 rounded-control bg-inset px-2.5 py-1.5 text-xs leading-snug text-attention shadow-hairline">
          {unavailableReason && <span data-sender-unavailable-reason className="font-medium">{unavailableReason}</span>}
          <span className="text-ink-2">
            {t(hasEnabled ? "chat-interactions.outbound_sender_pick_available" : "chat-interactions.outbound_sender_none_available")}
          </span>
        </div>
      )}
      {hintText && (
        <div role="status" data-sender-hint className="rounded-control bg-inset px-2.5 py-1.5 text-xs leading-snug text-ink-2 shadow-hairline">
          {hintText}
        </div>
      )}
    </fieldset>
  );

  return {
    picker,
    hasOptions,
    selectedKey,
    selected,
    canAllow,
    payload,
    reviewToken: hasOptions ? `${selectedKey}\0${activePick?.version ?? 0}` : "",
  };
}
