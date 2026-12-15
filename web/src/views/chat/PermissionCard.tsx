// Tool approval is not part of the chat's first screen: load the complete card with the first permission interaction,
// as CommandScreenCard does. Its optional question editor is a further chunk loaded only when that action opens.
import { Suspense, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type MouseEvent } from "react";
import { formatList, t } from "../../i18n";
import { ApprovalImpactLine, useApprovalReview } from "./ApprovalReview";
import { alwaysScope, offersAlways } from "../../lib/always-scope";
import { gatedCommandRiskLabel } from "../../lib/inbox";
import { lazyPage } from "../../lib/lazy-page";
import { ownerApprovalAttempt, replyOwnerApproval } from "../../lib/owner-approval";
import { stripPermissionProtocol } from "../../lib/permission-context";
import type { GatedCommandSummary, Interaction } from "../../lib/types";
import { Button, cx, Kbd, SECRET_INPUT, toast } from "../../ui/atoms";
import { useClamped } from "../../ui/use-clamped";
import { Icon } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import { isCommandInput, permissionDetail, permissionReason, summaryExtra } from "../../lib/tool-detail";
import { DIFF_TOOLS, DiffBlocks, diffStats, editDiffs, lineDiff } from "./ActionRow";
import { useChatCardTapGuard } from "./card-tap-guard";
import { CommandInputCard } from "./CommandInputCard";
import { DecisionCardContext } from "./decision-card";
import { RowConfirm } from "../settings/SettingsParts";
import { Card, CODE_BOX, permissionFrom, permissionTitle, resolve, useCardKeys } from "./Interactions";
import { usePermissionSender } from "./permission-sender";
import { usePermissionText } from "./permission-text";

const ApprovalQuestion = lazyPage(() => import("./ApprovalQuestion").then((m) => m.ApprovalQuestion));

/** A permission card: a command waiting for a line (#14527) has a card of its own, in this chunk so the chat's first
 *  screen carries none of it; any other is a tool approval. */
export function PermissionCard({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  return isCommandInput(ix) ? <CommandInputCard ix={ix} /> : <ToolPermissionCard ix={ix} sourceLabel={sourceLabel} sourceHref={sourceHref} onOpenSource={onOpenSource} />;
}

/** Where the "which subagent asks" line leads: with `sourceHref` it is a link; `onOpenSource` takes a plain click or
 *  Enter in the page instead of a navigation. Without `sourceHref` the line stays plain text. */
type SourceLink = { sourceLabel?: string; sourceHref?: string; onOpenSource?: () => void };

function ToolPermissionCard({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  const [busy, setBusy] = useState<"allow" | "always" | "deny" | "deny-inline" | "dismiss" | null>(null);
  const [replyBusy, setReplyBusy] = useState(false);
  const [questionOpen, setQuestionOpen] = useState(false);
  const [values, setValues] = useState<Record<string, string>>({});
  const fieldInputs = useRef(new Map<string, HTMLInputElement>());
  useLayoutEffect(() => {
    const inputs = fieldInputs.current;
    setValues({});
    return () => { for (const input of inputs.values()) input.value = ""; };
  }, [ix.id, ix.created_at]);
  const sending = useRef(false);
  const replyAttempt = useRef<{ target: string; id: string } | null>(null);
  const anyBusy = busy !== null || replyBusy;
  const sender = usePermissionSender(ix, { busy: anyBusy });
  const review = useApprovalReview(ix, sender.reviewToken);
  // The gate's summary explains the risk. The review state still controls confirmation.
  const impactLine = ix.gated_command && review.impact === "unknown" ? null : review.impact;
  const confirming = review.choice !== null;
  const go = async (body: Record<string, unknown>, kind: "allow" | "always" | "deny" | "deny-inline" | "dismiss") => {
    if (sending.current) return;
    sending.current = true;
    setBusy(kind);
    setValues({});
    try {
      await resolve(ix, body);
    } finally {
      sending.current = false;
      setBusy(null);
    }
  };
  const editable = usePermissionText(ix, {
    reviewing: confirming,
    busy: anyBusy,
    denying: busy === "deny-inline",
    onDeny: (body) => void go(body, "deny-inline"),
  });
  const canAllow = editable.canAllow && sender.canAllow && !(ix.fields ?? []).some((field) => !field.optional && !(values[field.key] ?? "").trim());
  const { cancel: cancelReview } = review;
  useEffect(() => {
    if (confirming && !canAllow) cancelReview();
  }, [confirming, canAllow, cancelReview]);
  const allowResolution = () => {
    if (!canAllow) return null;
    const body = editable.allow();
    const senderBody = sender.payload();
    if (!body || !senderBody) return null;
    return { ...body, ...senderBody, ...(ix.fields?.length ? { values: Object.fromEntries(ix.fields.map((field) => [field.key, values[field.key] ?? ""])) } : {}) };
  };
  const replyPhrase = ix.owner_proposal ? ix.owner_approval_phrases?.[0] : undefined;
  const canReply = Boolean(replyPhrase) && !ix.fields?.length && canAllow && (!sender.hasOptions || sender.selectedKey === ix.default_sender);
  const reply = async () => {
    if (!replyPhrase || !canReply || sending.current) return;
    sending.current = true;
    setReplyBusy(true);
    try {
      const attempt = ownerApprovalAttempt(ix, replyAttempt.current);
      replyAttempt.current = attempt;
      const error = await replyOwnerApproval(ix, replyPhrase, attempt.id);
      if (error) toast(error, "error");
      else replyAttempt.current = null;
    } finally {
      sending.current = false;
      setReplyBusy(false);
    }
  };
  const approve = (asReply = false) => {
    if (anyBusy || sending.current || (asReply ? !canReply : !canAllow)) return;
    if (review.request(asReply ? "reply" : "allow")) return;
    if (asReply) {
      void reply();
      return;
    }
    const body = allowResolution();
    if (!body) return;
    void go(body, "allow");
  };
  const allowAlways = () => {
    if (anyBusy || sending.current || !canAllow || editable.changed || sender.hasOptions) return;
    if (review.request("allow")) return;
    const body = allowResolution();
    if (body) void go({ ...body, always: true }, "always");
  };
  const confirm = () => {
    if (!confirming || anyBusy || sending.current || !canAllow) return;
    const choice = review.choice;
    review.cancel();
    if (choice === "reply") {
      if (!canReply) return;
      void reply();
      return;
    }
    const body = allowResolution();
    if (!body) return;
    void go(body, "allow");
  };
  // Enter allows (the Allow button), except while the independent question
  // editor is open, text/deny editing is active, or allowing is disabled. Deny is never a card-level key away.
  const keys = useCardKeys({
    enter: () => {
      if (confirming || anyBusy || sending.current || questionOpen || editable.composing || !canAllow) return false;
      approve();
    },
  });
  // Opening confirmation is deliberate. Keep the guard for the incoming request, so its first confirmation tap lands.
  const tapGuard = useChatCardTapGuard(ix);
  return (
    <Card
      kicker={t("chat-interactions.permission_kicker")}
      title={permissionTitle(ix)}
      previewWhenTitleHidden={ix.gated_command?.script}
      cardKeys={keys}
      tapGuard={tapGuard}
      onDismiss={ix.no_hand_back ? undefined : () => void go({ dismiss: true }, "dismiss")}
      busy={anyBusy}
      footer={
        <>
          <span className="flex min-w-0 gap-1.5">
            {!confirming && ix.can_clarify && (
              <Button tone="quiet" disabled={anyBusy} aria-expanded={questionOpen} onClick={() => setQuestionOpen((v) => !v)}>
                {t("chat-interactions.have_question")}
              </Button>
            )}
            <Button
              tone={editable.hasDenyNote ? (editable.denyOpen ? "secondary" : "primary") : "quiet"}
              busy={busy === "deny"}
              disabled={anyBusy}
              onClick={() => void go(editable.deny(), "deny")}
            >
              {t("chat-interactions.deny")}
            </Button>
          </span>
          <RowConfirm open={confirming && canAllow} onCancel={review.cancel} onConfirm={confirm}
            confirm={t("approval-impact.confirm")} busy={anyBusy} trigger={<span className="flex flex-wrap gap-1.5">
            {/* Only where an Always is kept (offersAlways): never on the manager's own cards or sender-option cards. */}
            {!review.impact && !sender.hasOptions && offersAlways(ix) && !editable.changed && (
              <Button tone="secondary" busy={busy === "always"} disabled={anyBusy || !canAllow} onClick={allowAlways}>
                {t("chat-interactions.always_allow")}
              </Button>
            )}
            {replyPhrase && (
              <Button tone="secondary" busy={replyBusy} disabled={anyBusy || !canReply} onClick={() => approve(true)}>
                {t("chat-interactions.owner_reply", { phrase: replyPhrase })}
              </Button>
            )}
            <Button tone={editable.hasDenyNote ? "secondary" : "primary"} busy={busy === "allow"} disabled={anyBusy || !canAllow} onClick={() => approve()}>
              {t("chat-interactions.allow")}
              {keys.focused && !questionOpen && !editable.composing && canAllow && <Kbd>Enter</Kbd>}
            </Button>
          </span>} />
        </>
      }
    >
      <PermissionBody ix={ix} sourceLabel={sourceLabel} sourceHref={sourceHref} onOpenSource={onOpenSource} />
      {sender.picker}
      {ix.fields?.map((field) => (
        <label key={field.key} className="mt-2 flex flex-col gap-1 text-meta font-medium text-ink">
          {field.label}
          <input
            ref={(input) => { if (input) fieldInputs.current.set(field.key, input); else fieldInputs.current.delete(field.key); }}
            type={field.secret ? "password" : "text"}
            value={values[field.key] ?? ""}
            onChange={(event) => setValues((current) => ({ ...current, [field.key]: event.target.value }))}
            onKeyDown={(event) => { if (event.key === "Enter") { event.preventDefault(); event.stopPropagation(); event.currentTarget.blur(); } }}
            placeholder={field.placeholder}
            disabled={anyBusy}
            required={!field.optional}
            autoComplete={field.secret ? "one-time-code" : "off"}
            autoCapitalize={field.secret ? "off" : undefined}
            autoCorrect={field.secret ? "off" : undefined}
            {...(field.secret ? SECRET_INPUT : {})}
            className="h-8 w-full min-w-0 rounded-control bg-surface px-2.5 text-meta text-ink shadow-btn outline-none placeholder:text-ink-3"
          />
        </label>
      ))}
      {editable.editor}
      {questionOpen && <Suspense fallback={null}><ApprovalQuestion ix={ix} busy={anyBusy} onClose={() => setQuestionOpen(false)} /></Suspense>}
      <ApprovalImpactLine impact={impactLine} />
      {!review.impact && !sender.hasOptions && alwaysScope(ix) && <p className="mt-2 text-label leading-relaxed text-ink-3">{alwaysScope(ix)}</p>}
    </Card>
  );
}

const SETTINGS_DIFF_MIN_CHARS = 80;

interface SettingsTextChange {
  setting: string;
  before: string;
  after: string;
  note?: string;
  truncated: boolean;
}

/** Extract a non-sensitive long or multi-line persona_settings change for line-level diff preview and full-text
 *  expansion. Short single-line settings stay compact on the hub's summary; redacted or secret-field cards never
 *  render plaintext diffs. */
function settingsTextChange(ix: Interaction): SettingsTextChange | null {
  if (ix.tool_name !== "persona_settings") return null;
  if (ix.fields?.some((f) => f.secret)) return null;
  const input = ix.tool_input;
  if (!input || typeof input !== "object" || input.redacted === true) return null;
  if (typeof input.before !== "string" || typeof input.after !== "string") return null;
  const { before, after } = input;
  const longOrMultiline =
    before.includes("\n") || after.includes("\n") || before.length > SETTINGS_DIFF_MIN_CHARS || after.length > SETTINGS_DIFF_MIN_CHARS;
  if (!longOrMultiline) return null;
  const setting =
    typeof input.setting === "string" && input.setting.trim()
      ? input.setting.trim()
      : typeof input.key === "string"
        ? input.key.trim()
        : "";
  const note = typeof input.note === "string" && input.note.trim() ? input.note.trim() : undefined;
  return { setting, before, after, note, truncated: input.truncated === true };
}

/** The card's source and details. Gated commands have their own node-derived summary and command disclosure. */
export function PermissionBody({ ix, sourceLabel, sourceHref, onOpenSource }: { ix: Interaction } & SourceLink) {
  const card = useContext(DecisionCardContext);
  const context = card?.interaction === ix ? card.permissionContext : undefined;
  const agentText = context?.rationale?.text || stripPermissionProtocol(ix.context_text ?? "");
  const hideContext = ix.secret || ix.fields?.some((field) => field.secret) || (isCommandApproval(ix) && !approvalCommand(ix));
  const text = hideContext ? undefined : agentText || context?.request?.text;
  // a subagent's call (Claude Code sends its parent's session with agent_id and agent_type): say which one asks
  // (#4376); the main session's own cards (agent_type alone, as `claude --agent x` sets it, or "main") say nothing
  const from = sourceLabel ?? permissionFrom(ix);
  // a plain left click or a keyboard Enter goes to onOpenSource; modifier and middle clicks, and a link with no
  // callback, keep the browser's own navigation (new tab, new window, copy link)
  const openSource = (e: MouseEvent<HTMLAnchorElement>) => {
    if (!onOpenSource || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    e.preventDefault();
    onOpenSource();
  };
  return (
    <div className="flex flex-col gap-2">
      {from &&
        (sourceHref ? (
          <p data-permission-from title={from} className="flex min-w-0 text-label leading-snug text-ink-3">
            <a
              href={sourceHref}
              onClick={openSource}
              className="relative -my-4 flex w-full min-w-0 items-center rounded-sm py-4 underline underline-offset-2 transition-colors hover:text-ink focus-visible:text-ink focus-visible:outline-2 focus-visible:outline-offset-2"
            >
              <span className="truncate">{from}</span>
            </a>
          </p>
        ) : (
          <p data-permission-from title={from} className="truncate text-[12px] leading-snug text-ink-3">{from}</p>
        ))}
      {!hideContext && ix.kind === "permission" && ix.gated_command && ix.outward_write && ix.message_preview &&
        <MessagePreviewBlock preview={ix.message_preview} />}
      {ix.gated_command
        ? <GatedPermissionDetails ix={ix} summary={ix.gated_command} fullCommand={!!text} />
        : <ToolPermissionDetails ix={ix} fullCommand={!!text} />}
      {text && <PermissionContextBlock key={ix.id} text={text} agent={!!agentText} viewSource={context?.sourceItemId ? card?.viewSource : undefined} />}
    </div>
  );
}

function MessagePreviewBlock({ preview }: { preview: NonNullable<Interaction["message_preview"]> }) {
  const target = preview.target_name?.trim();
  const id = preview.target_id?.trim();
  if (!id || !preview.body?.trim()) return null;
  return (
    <div data-message-preview="" className="flex min-w-0 flex-col gap-1.5 rounded-control bg-inset px-2.5 py-2 shadow-hairline">
      <p data-message-preview-target={preview.target_kind ?? ""} className="text-label text-ink [overflow-wrap:anywhere]">
        <span className="text-submeta text-ink-3">{t("chat-interactions.message_preview_to")}</span>{" "}
        {target && target !== id && <bdi className="font-medium">{target} </bdi>}
        <bdi>{id}</bdi>
      </p>
      {!!preview.mentions?.length && (
        <p data-message-preview-mentions="" className="flex flex-wrap gap-1 text-submeta text-ink-2">
          {t("chat-interactions.message_preview_mentions")}
          {preview.mentions.map((label) => <span key={label} className="rounded-control bg-surface px-1.5 [overflow-wrap:anywhere]">@{label}</span>)}
        </p>
      )}
      <div data-message-preview-body="" role="group" aria-label={t("chat-interactions.message_preview_body")}
        className="max-h-56 overflow-y-auto whitespace-pre-wrap [overflow-wrap:anywhere] text-meta leading-relaxed text-ink">
        {preview.body}
      </div>
      {preview.truncated && <p data-message-preview-truncated="" className="text-submeta font-medium text-attention">{t("chat-interactions.message_preview_truncated")}</p>}
    </div>
  );
}

function PermissionContextBlock({ text, agent, viewSource }: { text: string; agent: boolean; viewSource?: () => void }) {
  const [expanded, setExpanded] = useState(false);
  const clamp = useClamped<HTMLDivElement>(expanded, "y", text);
  return (
    <div data-permission-context="" className="flex min-w-0 flex-col gap-1 rounded-control bg-inset px-2.5 py-2 shadow-hairline">
      <div className="flex min-w-0 flex-wrap items-center gap-1 text-submeta font-medium text-ink-3">
        <span className="[overflow-wrap:anywhere]">{t(agent ? "chat-interactions.permission_context_label" : "chat-interactions.permission_context_request")}</span>
        {viewSource && (
          <button type="button" data-permission-context-jump="" onClick={viewSource}
            className="touch-hit ml-auto inline-flex items-center gap-1 rounded-sm hover:text-ink focus-visible:outline-2 focus-visible:outline-offset-2">
            <Icon name="cornerDownRight" size={12} />
            {t("chat-interactions.permission_context_jump")}
          </button>
        )}
      </div>
      <div ref={clamp.ref} className={cx("text-meta whitespace-pre-wrap [overflow-wrap:anywhere]", expanded ? "max-h-32 overflow-y-auto" : "line-clamp-3")}>{text}</div>
      {(expanded || clamp.cut) && <button type="button" aria-expanded={expanded} onClick={() => setExpanded(!expanded)}
        className="touch-hit self-start text-submeta text-ink-3 hover:text-ink">{t(expanded ? "chat-report.collapse" : "chat-report.expand")}</button>}
    </div>
  );
}

function isCommandApproval(ix: Interaction) {
  return !!ix.gated_command || ["Bash", "exec_command", "shell"].includes(ix.tool_name ?? "");
}

function approvalCommand(ix: Interaction): string | undefined {
  if (!isCommandApproval(ix)) return;
  const input = ix.tool_input;
  if (input?.command !== undefined && input.cmd !== undefined) return;
  const value = input?.command ?? input?.cmd;
  if (typeof value === "string") return value;
  if (Array.isArray(value) && value.length && value.every((arg) => typeof arg === "string")) return JSON.stringify(value);
}

function CommandPreview({ command, full }: { command: string; full: boolean }) {
  if (!full) return <CollapsibleCommand command={command} />;
  return (
    <pre data-approval-command-preview="" className="min-w-0 rounded-control bg-inset px-2.5 py-1.5 font-mono text-submeta leading-relaxed whitespace-pre-wrap text-ink shadow-hairline [overflow-wrap:anywhere]">{command}</pre>
  );
}

function CollapsibleCommand({ command }: { command: string }) {
  const [expanded, setExpanded] = useState(false);
  const bodyId = useId();
  const full = command.trimEnd();
  const preview = full.match(/^.*\S.*$/m)?.[0] ?? full;
  const clamp = useClamped<HTMLDivElement>(expanded, "x", preview);
  const collapsible = full.includes("\n") || clamp.cut;
  return (
    <div data-approval-command-row="" data-expanded={expanded}
      className={cx("flex min-w-0 gap-2 rounded-control bg-inset px-2.5 py-1.5 shadow-hairline", expanded ? "items-start" : "items-center")}>
      <div id={bodyId} ref={clamp.ref} data-approval-command-preview=""
        onClick={collapsible && !expanded ? () => {
          if (!window.getSelection()?.toString()) setExpanded(true);
        } : undefined}
        className={cx("min-w-0 flex-1 font-mono text-submeta leading-relaxed",
          expanded ? "whitespace-pre-wrap text-ink [overflow-wrap:anywhere]" : cx("truncate text-ink-2", collapsible && "cursor-pointer"))}>
        {expanded ? command : preview}
      </div>
      {collapsible && (
        <button type="button" data-approval-command-toggle="" aria-expanded={expanded} aria-controls={bodyId}
          onClick={() => setExpanded((value) => !value)}
          className="touch-hit shrink-0 rounded-sm text-submeta font-medium whitespace-nowrap text-ink-3 hover:text-ink focus-visible:text-ink">
          {t(expanded ? "chat-report.collapse" : "chat-report.expand")}
        </button>
      )}
    </div>
  );
}

function GatedPermissionDetails({ ix, summary, fullCommand }: { ix: Interaction; summary: GatedCommandSummary; fullCommand: boolean }) {
  const [open, setOpen] = useState(false);
  const detailsID = useId();
  const disclosure = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (open) disclosure.current?.scrollIntoView?.({ block: "nearest" });
  }, [open]);
  const input = ix.tool_input ?? {};
  const command = approvalCommand(ix);
  const commandKey = command && (command === input.command ? "command" : command === input.cmd ? "cmd" : undefined);
  const parameters = open && commandKey ? Object.fromEntries(Object.entries(input).filter(([key]) => key !== commandKey)) : input;
  const hasInput = Object.keys(input).length > 0;
  const risk = summary.risk;
  const tone = risk === "read" ? "bg-field text-ink-2" : risk === "write" ? "bg-danger-wash text-ink" : "bg-field text-attention";
  const lead = summary.script
    ? risk === "write" ? t("chat-interactions.gated_script_write") : t("chat-interactions.gated_script_unknown")
    : risk === "read" || risk === "write" ? "" : t("chat-interactions.gated_command_unknown");
  return (
    <div className="flex min-w-0 flex-col gap-1">
      <div>
        <span className={`inline-flex rounded-full px-2 py-0.5 text-label font-semibold ${tone}`} data-gated-risk={risk}>
          {gatedCommandRiskLabel(risk)}
        </span>
      </div>
      {summary.references?.length ? (
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-label text-ink-2">
          <span>{t("chat-interactions.gated_references")}</span>
          {summary.references.map((ref) => <code key={ref} className="rounded-control bg-field px-1.5 py-0.5 [overflow-wrap:anywhere] text-ink">{ref}</code>)}
        </div>
      ) : null}
      {lead ? (
        <p className="text-meta leading-relaxed text-ink" data-gated-summary>{lead}</p>
      ) : ix.summary && ix.summary !== command && <pre className={CODE_BOX}>{ix.summary}</pre>}
      {summary.script && (
        <p className="text-label leading-relaxed text-ink-2">
          {summary.interpreters?.length
            ? t("chat-interactions.gated_script_with", { count: summary.line_count, interpreter: formatList(summary.interpreters) })
            : t("chat-interactions.gated_script_lines", { count: summary.line_count })}
          {summary.local_files && <> · {t("chat-interactions.gated_local_files")}</>}
        </p>
      )}
      {command && !ix.secret && <CommandPreview key={`${ix.id}:${command}`} command={command} full={fullCommand} />}
      {hasInput && (
        <div ref={disclosure} className="flex min-w-0 scroll-mb-12 flex-col gap-1">
          <button type="button" aria-expanded={open} aria-controls={detailsID} onClick={() => setOpen((value) => !value)}
            className="touch-hit flex items-center gap-1 self-start rounded-control text-label font-medium text-ink-2 hover:text-ink">
            <Icon name="chevron" size={12} stroke={2.2} className={open ? "" : "-rotate-90"} />
            {command
              ? open ? t("chat-interactions.gated_hide_command") : t("chat-interactions.gated_show_command")
              : open ? t("chat-interactions.hide_input") : t("chat-interactions.show_input")}
          </button>
          <div id={detailsID} hidden={!open}>
            {open && (
              <div className="flex min-w-0 flex-col gap-2">
                {command && <pre className={CODE_BOX} data-gated-command data-approval-command>{command}</pre>}
                {Object.keys(parameters).length > 0 && (
                  <div>
                    <p className="mb-1 text-label text-ink-2">{t("chat-interactions.gated_parameters")}</p>
                    <pre className={CODE_BOX}>{JSON.stringify(parameters, null, 2)}</pre>
                  </div>
                )}
              </div>
            )}
          </div>
        </div>
      )}
    </div>
  );
}

/** Regular tools keep their field-by-field preview and their raw parameter disclosure. */
function ToolPermissionDetails({ ix, fullCommand }: { ix: Interaction; fullCommand: boolean }) {
  const input = ix.tool_input ?? {};
  const hasInput = Object.keys(input).length > 0;
  const detail = permissionDetail(ix.tool_name, input);
  const command = !ix.secret && approvalCommand(ix);
  const settingsChange = settingsTextChange(ix);
  const diffs = detail && DIFF_TOOLS.has(ix.tool_name ?? "") ? editDiffs({ id: ix.id, seq: 0, role: "assistant", kind: "tool_use", tool_name: ix.tool_name, tool_input: input }) : null;
  const settingsDiffs = useMemo(
    () => (settingsChange ? [lineDiff(settingsChange.before, settingsChange.after)] : null),
    [settingsChange?.before, settingsChange?.after],
  );
  const settingsStats = useMemo(() => (settingsDiffs ? diffStats(settingsDiffs) : null), [settingsDiffs]);
  const reason = permissionReason(ix.agent, ix.reason);
  const extra = detail ? summaryExtra(ix.summary, detail.fields) : "";
  const extraShown = extra && extra !== detail?.note && extra !== reason && !detail?.fields.some((f) => f.value === extra);
  const lead = detail || settingsChange || ix.summary === command ? undefined : ix.summary?.trim();
  const hasPreview = Boolean(command || detail || settingsChange || lead);
  const [showFull, setShowFull] = useState(false);
  const [showInput, setShowInput] = useState(!hasPreview);
  return (
    <>
      {reason && <p className="text-[13px] leading-relaxed whitespace-pre-wrap text-ink-2">{reason}</p>}
      {detail?.note && <p className="text-[13px] leading-relaxed whitespace-pre-wrap text-ink">{detail.note}</p>}
      {command && (
        <div>
          <div className="mb-1 text-[11px] font-medium text-ink-3">{t("chat-interactions.field_command")}</div>
          <CommandPreview key={`${ix.id}:${command}`} command={command} full={fullCommand} />
        </div>
      )}
      {!command && detail?.fields.map((f) => (
        <div key={f.label}>
          <div className="mb-1 text-[11px] font-medium text-ink-3">{t(`chat-interactions.field_${f.label}`)}</div>
          <pre className={CODE_BOX}>{f.value}</pre>
        </div>
      ))}
      {diffs && diffs.length > 0 && (
        <div>
          <div className="mb-1 text-[11px] font-medium text-ink-3">{t(ix.tool_name === "Write" ? "chat-interactions.field_content" : "chat-interactions.field_changes")}</div>
          <div className="flex max-h-48 flex-col gap-2 overflow-auto">
            <DiffBlocks diffs={diffs} />
          </div>
        </div>
      )}
      {settingsChange && settingsDiffs && (
        <div className="flex flex-col gap-2" data-settings-change>
          {(settingsChange.setting || (settingsStats && (settingsStats.add > 0 || settingsStats.del > 0))) && (
            <div className="flex flex-wrap items-center justify-between gap-x-2 gap-y-0.5" data-settings-diff-header>
              {settingsChange.setting && <span className="min-w-0 text-xs font-medium text-ink">{settingsChange.setting}</span>}
              {settingsStats && (settingsStats.add > 0 || settingsStats.del > 0) && (
                <span className="flex items-center gap-1.5 font-mono text-xs tabular-nums">
                  {settingsStats.add > 0 && <span className="text-diff-add-fg">+{settingsStats.add}</span>}
                  {settingsStats.del > 0 && <span className="text-diff-del-fg">−{settingsStats.del}</span>}
                </span>
              )}
            </div>
          )}
          {settingsChange.note && <p className="text-xs leading-relaxed whitespace-pre-wrap text-ink-2">{settingsChange.note}</p>}
          <div>
            <div className="mb-1 text-submeta font-medium text-ink-3">{t("chat-interactions.field_changes")}</div>
            <div className="flex max-h-56 flex-col gap-2 overflow-auto" data-settings-diff>
              <DiffBlocks diffs={settingsDiffs} wrap />
            </div>
          </div>
          {settingsChange.truncated && <p className="text-submeta text-ink-3">{t("chat-interactions.diff_truncated")}</p>}
          <button
            type="button"
            data-settings-full-toggle
            aria-expanded={showFull}
            onClick={() => setShowFull((v) => !v)}
            className="touch-hit flex items-center gap-1 self-start text-xs whitespace-nowrap text-ink-3 transition-colors hover:text-ink"
          >
            <Icon name="chevron" size={11} stroke={2.4} style={{ transform: showFull ? "none" : "rotate(-90deg)", transition: "transform 150ms" }} />
            {t(showFull ? "chat-interactions.hide_full_change" : "chat-interactions.show_full_change")}
          </button>
          {showFull && (
            <div className="flex flex-col gap-2" data-settings-full-change>
              <div>
                <div className="mb-1 text-submeta font-medium text-ink-3">{t("chat-interactions.field_before")}</div>
                <pre className={CODE_BOX} data-settings-full-before>{settingsChange.before || t("chat-interactions.empty_value")}</pre>
              </div>
              <div>
                <div className="mb-1 text-submeta font-medium text-ink-3">{t("chat-interactions.field_after")}</div>
                <pre className={CODE_BOX} data-settings-full-after>{settingsChange.after || t("chat-interactions.empty_value")}</pre>
              </div>
            </div>
          )}
        </div>
      )}
      {extraShown && <p className="text-[12.5px] leading-relaxed whitespace-pre-wrap text-ink-2">{extra}</p>}
      {lead && (ix.format === "markdown" ? <Markdown text={lead} small compact /> : <pre className={CODE_BOX}>{lead}</pre>)}
      {hasInput && hasPreview && (
        <button type="button" aria-expanded={showInput} onClick={() => setShowInput((v) => !v)} className="touch-hit flex items-center gap-1 self-start text-[11.5px] whitespace-nowrap text-ink-3 transition-colors hover:text-ink">
          <Icon name="chevron" size={11} stroke={2.4} style={{ transform: showInput ? "none" : "rotate(-90deg)", transition: "transform 150ms" }} />
          {t(showInput ? "chat-interactions.hide_input" : "chat-interactions.show_input")}
        </button>
      )}
      {showInput && command && <pre className={CODE_BOX} data-approval-command>{command}</pre>}
      {showInput && <pre className={CODE_BOX} data-approval-parameters>{JSON.stringify(input, null, 2)}</pre>}
    </>
  );
}
