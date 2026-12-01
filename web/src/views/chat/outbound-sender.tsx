import { useId, useState, type KeyboardEvent } from "react";
import { t } from "../../i18n";
import type { SenderOption } from "../../lib/types";
import { cx } from "../../ui/atoms";

export interface OutboundSenderSelectionParams {
  /** Stable identity for this card/dialog scope so changing items/versions resets explicit picks. */
  scopeKey: string;
  options?: readonly SenderOption[];
  defaultSender?: string;
  busy?: boolean;
  /** True while `/senders` is initially loading or refreshing; locks picker and disables send until resolved. */
  loading?: boolean;
}

export interface OutboundSenderSelection {
  options: readonly SenderOption[];
  hasOptions: boolean;
  defaultKey: string;
  selectedKey: string;
  selectedIndex: number;
  selected: SenderOption | undefined;
  hasEnabled: boolean;
  /** True when not loading and either there are no prepared options (legacy/non-IM) or an enabled option with a non-empty key is selected. */
  canSend: boolean;
  /** Non-empty selected sender key when not loading, options exist, and the selection is enabled; undefined otherwise. */
  effectiveSelected: string | undefined;
  focusIndex: number;
  busy: boolean;
  loading: boolean;
  hintText: string;
  unavailableReason: string;
  reviewToken: string;
  select: (key: string) => void;
  onGroupKeyDown: (e: KeyboardEvent<HTMLDivElement>) => void;
  payload: () => { selected_sender?: string } | null;
}

export interface OutboundSenderPickerProps {
  selection: OutboundSenderSelection;
  /** "cards" renders the accessible radio list (with optional progressive disclosure for a single option). */
  variant?: "cards";
  /** Copy tone: "allow" for approval cards, "send" for direct/suggestion send surfaces. */
  actionTone?: "allow" | "send";
  /** When true, a single enabled option matching defaultSender with no hint renders as a compact single-line indicator. */
  compactSingle?: boolean;
  /** Wrapper spacing/layout class. Defaults to "mt-2". */
  className?: string;
  /** Adds data-permission-sender on the fieldset for PermissionCard compatibility. */
  permissionMarker?: boolean;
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

/** Shared lazy single-select outbound sender state hook.
 *  Strictly honors server `defaultSender` (never auto-promotes an empty, disabled, or unmatched default to a user option),
 *  clears stale picks across option refreshes (including R1 -> R2 -> R1 jitter), keeps disabled options inspectable so
 *  their `unavailable_reason` is shown while blocking send/allow, and exposes roving tabIndex keyboard navigation. */
export function useOutboundSenderSelection({
  scopeKey,
  options,
  defaultSender,
  busy = false,
  loading = false,
}: OutboundSenderSelectionParams): OutboundSenderSelection {
  const list = options ?? [];
  const hasOptions = list.length > 0;
  const defaultKey = hasOptions && defaultSender && list.some((o) => Boolean(o.key) && o.key === defaultSender)
    ? defaultSender
    : "";
  const resetKey = hasOptions
    ? `${scopeKey}\0${defaultKey}\0${senderOptionsSignature(list)}`
    : "";
  const [picked, setPicked] = useState<{ resetKey: string; key: string; version: number } | null>(null);
  if (picked && picked.resetKey !== resetKey) {
    setPicked(null);
  }

  const activePick = picked && picked.resetKey === resetKey ? picked : null;
  const selectedKey = !hasOptions
    ? ""
    : activePick && activePick.key && list.some((o) => Boolean(o.key) && o.key === activePick.key)
      ? activePick.key
      : defaultKey;
  const selectedIndex = hasOptions && selectedKey ? list.findIndex((o) => o.key === selectedKey) : -1;
  const selected = selectedIndex >= 0 ? list[selectedIndex] : undefined;
  const hasEnabled = hasOptions && list.some((o) => Boolean(o.key) && !o.disabled);
  const locked = busy || loading;
  const canSend = !loading && (!hasOptions || Boolean(selected && selected.key && !selected.disabled));
  const effectiveSelected = !loading && hasOptions && canSend && selected?.key ? selected.key : undefined;
  const focusIndex = selectedIndex >= 0 ? selectedIndex : 0;

  const select = (key: string) => {
    if (locked || !hasOptions || !key || !list.some((o) => Boolean(o.key) && o.key === key)) return;
    if (key === selectedKey) return;
    setPicked((prev) => ({
      resetKey,
      key,
      version: (prev && prev.resetKey === resetKey ? prev.version : 0) + 1,
    }));
  };

  const onGroupKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (locked || !hasOptions || e.ctrlKey || e.metaKey || e.altKey || e.shiftKey) return;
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
    if (loading) return null;
    if (!hasOptions) return {};
    if (!canSend || !selected || !selected.key) return null;
    return { selected_sender: selected.key };
  };

  const hintText = selected?.hint?.trim() ?? "";
  const unavailableReason = selected?.unavailable_reason?.trim() ?? "";

  return {
    options: list,
    hasOptions,
    defaultKey,
    selectedKey,
    selectedIndex,
    selected,
    hasEnabled,
    canSend,
    effectiveSelected,
    focusIndex,
    busy,
    loading,
    hintText,
    unavailableReason,
    reviewToken: hasOptions ? `${selectedKey}\0${activePick?.version ?? 0}` : "",
    select,
    onGroupKeyDown,
    payload,
  };
}

/** Shared lazy outbound sender picker with progressive disclosure:
 *  - 0 options -> null
 *  - 1 enabled option matching default with no hint (when compactSingle is true) -> compact single-line identity indicator
 *  - multiple options, disabled option, missing default, or hint -> full accessible role="radiogroup" cards */
export function OutboundSenderPicker({
  selection,
  variant = "cards",
  actionTone = "send",
  compactSingle = true,
  className = "mt-2",
  permissionMarker = false,
}: OutboundSenderPickerProps) {
  const labelId = useId();
  if (!selection.hasOptions) return null;

  const {
    options: list,
    defaultKey,
    selectedKey,
    selected,
    hasEnabled,
    focusIndex,
    busy,
    loading,
    hintText,
    unavailableReason,
    select,
    onGroupKeyDown,
  } = selection;

  const singleCompact = compactSingle
    && variant === "cards"
    && list.length === 1
    && Boolean(selected && selected.key && selected.key === defaultKey && !selected.disabled && !hintText);

  if (singleCompact && selected) {
    const scopeCue = scopeCueLabel(selected.chat_scope);
    return (
      <div
        data-outbound-sender="compact"
        data-sender-key={selected.key}
        className={cx("flex min-w-0 flex-wrap items-center gap-1.5 text-xs text-ink-3", className)}
      >
        <span className="shrink-0">{t("chat-interactions.outbound_sender_label")}</span>
        <span className="min-w-0 truncate font-medium text-ink-2">{selected.label}</span>
        {scopeCue && (
          <span
            data-sender-scope={selected.chat_scope}
            className={cx(
              "rounded-chip px-1.5 py-0.5 text-submeta font-medium whitespace-nowrap",
              selected.chat_scope === "owner_dm"
                ? "bg-accent-tint text-accent-ink"
                : "bg-inset text-ink-2 shadow-hairline",
            )}
          >
            {scopeCue}
          </span>
        )}
        {selected.detail && (
          <span className="min-w-0 truncate text-label text-ink-3">· {selected.detail}</span>
        )}
      </div>
    );
  }

  const pickRequiredKey = actionTone === "allow"
    ? "chat-interactions.outbound_sender_pick_required"
    : "chat-interactions.outbound_sender_pick_send";
  const pickAvailableKey = actionTone === "allow"
    ? "chat-interactions.outbound_sender_pick_available"
    : "chat-interactions.outbound_sender_pick_available_send";
  const noneAvailableKey = actionTone === "allow"
    ? "chat-interactions.outbound_sender_none_available"
    : "chat-interactions.outbound_sender_none_available_send";

  return (
    <fieldset
      disabled={busy || loading}
      className={cx("flex min-w-0 flex-col gap-1.5", className)}
      data-outbound-sender="cards"
      data-permission-sender={permissionMarker ? "" : undefined}
    >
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
          {t(hasEnabled ? pickRequiredKey : noneAvailableKey)}
        </div>
      )}
      {selected?.disabled && (
        <div role="status" data-sender-status className="flex flex-col gap-0.5 rounded-control bg-inset px-2.5 py-1.5 text-xs leading-snug text-attention shadow-hairline">
          {unavailableReason && <span data-sender-unavailable-reason className="font-medium">{unavailableReason}</span>}
          <span className="text-ink-2">
            {t(hasEnabled ? pickAvailableKey : noneAvailableKey)}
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
}
