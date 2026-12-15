// A decision in the Needs you tray that can be answered on its row (#3804, docs/assistant/todos.md "Waiting for the
// owner"): what is to be decided, where the task came from and where it stands in one line, what each option leads to,
// the options as buttons (the recommended one first, the only solid one), what happens when nobody answers, and an
// inline custom-instruction input right under the options.
// The answers that are no option — "You decide", "This isn't what I
// asked for", "Tell me the background first" — and the options that do not fit the row are in its ⋯ menu. Option answers
// go through POST /todos/{id}/accept (lib/feed acceptBrief), as the recommendation's OK always did; a written answer uses
// the decision's ask or routed answer on an older hub (DecisionReply).
import { openTask } from "../../lib/handoff";
import { useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { EvidenceLink } from "./EvidenceLink";
import { DecisionReply, decisionReplyTarget } from "./DecisionReply";
import { acceptBrief, type AskAnswer } from "../../lib/feed";
import { clock } from "../../lib/format";
import { sameManager } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { hubHas, refreshTodos, useStore } from "../../lib/store";
import { askOptions, type AskResponse, type Todo, type TodoAsk } from "../../lib/todos";
import type { TodoDecisionOption } from "../../lib/todo-board-wire";
import { Button, cx, IconButton, Menu, toast, useMenu } from "../../ui/atoms";
import { useClamped } from "../../ui/use-clamped";
import type { MenuItem } from "../../ui/menu-model";
import { RecommendedTag } from "../../ui/RecommendedTag";
import { BriefingMark } from "./BriefingMark";
import { DecisionContent, decisionMachine } from "./DecisionContent";
import { DecisionVisualEvidence } from "./DecisionVisualEvidence";

/** Where answering the round stands: not yet, being sent, or answered (with what the row then says). */
type Answering = { state: "idle" } | { state: "busy"; key: string } | { state: "done"; text: string };

/** A dialog that has the Agent's terminal and kept the answer from it (423 dialog_open, #7343): its first line ("" when the
 *  hub could not read it) and the Agent whose terminal it is, when the hub said. */
type Blocker = { dialog: string; mid?: string; sid?: string };

/** The blocker a failed answer is, or undefined for any other failure. */
export function dialogBlocker(e: unknown): Blocker | undefined {
  if (!(e instanceof ApiError) || e.code !== "dialog_open") return undefined;
  const str = (v: unknown) => (typeof v === "string" && v ? v : undefined);
  return { dialog: str(e.body.dialog) ?? "", mid: str(e.body.machine_id), sid: str(e.body.session_id) };
}

/** The fixed answers in the menu's order. */
const RESPONSES: AskResponse[] = ["decide_yourself", "not_what_i_asked", "explain_first"];

/** The fixed answers this hub takes for the ask; none from a hub that does not know them. */
function askResponses(ask: TodoAsk): AskResponse[] {
  return RESPONSES.filter((r) => ask.responses?.includes(r));
}

const RESPONSE_LABEL: Record<AskResponse, string> = {
  decide_yourself: "assistant-decisionrow.decide_yourself",
  not_what_i_asked: "assistant-decisionrow.not_what_i_asked",
  explain_first: "assistant-decisionrow.explain_first",
};
const RESPONSE_DETAIL: Record<AskResponse, string> = {
  decide_yourself: "assistant-decisionrow.decide_yourself_detail",
  not_what_i_asked: "assistant-decisionrow.not_what_i_asked_detail",
  explain_first: "assistant-decisionrow.explain_first_detail",
};

/** What happens when nobody answers: the recommendation is taken at the deadline, or never; "" when the hub said neither. */
export function defaultLine(ask: Pick<TodoAsk, "default" | "deadline">): string {
  if (ask.default === "never") return t("assistant-decisionrow.default_never");
  const at = ask.default === "taken" ? clock(ask.deadline) : "";
  return at ? t("assistant-decisionrow.default_at", { time: at }) : "";
}

/** How many of the option buttons fit beside the row's fixed controls, the first always: each button's width is read
 *  while it is drawn and kept, so a row that widens again gets its buttons back. All of them until it is laid out. */
function useFitting(count: number, round: string) {
  const row = useRef<HTMLDivElement>(null);
  const widths = useRef<number[]>([]);
  const [fit, setFit] = useState(count);
  useLayoutEffect(() => {
    widths.current = [];
    setFit(count);
  }, [count, round]);
  useLayoutEffect(() => {
    const el = row.current;
    if (!el || el.closest('[data-assistant-tray="needs"]') || typeof ResizeObserver === "undefined") return;
    const measure = () => {
      const options = [...el.querySelectorAll<HTMLElement>("[data-decision-option]")];
      // a label's own width, also while its button is cut short: the button less what the label shows, plus all of it
      options.forEach((label, i) => {
        const button = label.closest("button") ?? label;
        widths.current[i] = button.offsetWidth - label.clientWidth + label.scrollWidth;
      });
      if (widths.current.length < count || !el.clientWidth) return; // not laid out, or some never drawn yet
      const box = getComputedStyle(el);
      const gap = parseFloat(box.columnGap) || 0;
      let left = el.clientWidth - (parseFloat(box.paddingLeft) || 0) - (parseFloat(box.paddingRight) || 0);
      for (const tail of el.querySelectorAll<HTMLElement>("[data-decision-tail]")) left -= tail.offsetWidth + gap;
      let n = 0;
      for (const w of widths.current.slice(0, count)) {
        if (n > 0 && w > left) break;
        left -= w + gap;
        n++;
      }
      setFit(Math.max(1, n));
    };
    measure();
    const ro = new ResizeObserver(measure);
    ro.observe(el);
    return () => ro.disconnect();
  }, [count, round, fit]);
  return { row, fit: Math.min(fit, count) };
}

export function DecisionRow({ todo, ask, rowKey, admission, onBusyChange, onAnswered, blocked = false, footer, hideTitle = false, hideBriefingMark = false }: { todo: Pick<Todo, "id" | "title" | "origin" | "manager" | "view" | "agents">; ask: TodoAsk; rowKey?: string; admission?: { current: boolean }; onBusyChange?: (busy: boolean) => void; onAnswered?: () => void; blocked?: boolean; footer?: ReactNode; hideTitle?: boolean; hideBriefingMark?: boolean }) {
  const options = askOptions(ask);
  const responses = askResponses(ask);
  const [answering, setAnswering] = useState<Answering>({ state: "idle" });
  const [replyBusyRound, setReplyBusyRound] = useState<string | null>(null);
  const [replyUncertainRound, setReplyUncertainRound] = useState<string | null>(null);
  const [replyActive, setReplyActive] = useState(false);
  const [pointerInActions, setPointerInActions] = useState(false);
  const holdingPointer = useRef(false);
  const releaseFrame = useRef<number | null>(null);
  const clearPointerHold = useRef<() => void>(() => {});
  const [replyDoneRound, setReplyDoneRound] = useState<string | null>(null);
  const replyBusy = replyBusyRound === ask.asked_at;
  const replyUncertain = replyUncertainRound === ask.asked_at;
  const replyDone = replyDoneRound === ask.asked_at;
  const [blocker, setBlocker] = useState<Blocker>();
  const replyId = useId();
  const todoAsks = useStore((s) => hubHas(s.features, "todo_asks"));
  const replyTarget = decisionReplyTarget(todo, ask, todoAsks);
  // Admit one answer synchronously, before React disables the other buttons.
  const ownAdmission = useRef(false);
  const admitted = admission ?? ownAdmission;
  const menu = useMenu();
  const { row, fit } = useFitting(options.length, ask.asked_at);
  const busy = answering.state === "busy";
  const disabled = busy || blocked || replyBusy || replyUncertain;
  const open = () => openTask(todo.id);

  // Hold sticky off while a pointer press started inside the unstuck action area so textarea blur on mousedown
  // never jumps sibling buttons away before mouseup/click completes.
  const holdStickyDuringPointer = () => {
    if (!footer || (!replyActive && !holdingPointer.current)) return;
    if (releaseFrame.current !== null) {
      cancelAnimationFrame(releaseFrame.current);
      releaseFrame.current = null;
    }
    if (holdingPointer.current) return;
    holdingPointer.current = true;
    setPointerInActions(true);
    const scheduleRelease = () => {
      if (releaseFrame.current !== null) return;
      releaseFrame.current = requestAnimationFrame(() => {
        clearPointerHold.current();
        setPointerInActions(false);
      });
    };
    const detach = () => {
      window.removeEventListener("pointerup", scheduleRelease, true);
      window.removeEventListener("pointercancel", scheduleRelease, true);
      window.removeEventListener("mouseup", scheduleRelease, true);
      window.removeEventListener("blur", scheduleRelease);
      if (releaseFrame.current !== null) {
        cancelAnimationFrame(releaseFrame.current);
        releaseFrame.current = null;
      }
      holdingPointer.current = false;
    };
    clearPointerHold.current = detach;
    window.addEventListener("pointerup", scheduleRelease, true);
    window.addEventListener("pointercancel", scheduleRelease, true);
    window.addEventListener("mouseup", scheduleRelease, true);
    window.addEventListener("blur", scheduleRelease);
  };
  useEffect(() => () => clearPointerHold.current(), []);

  const answer = (key: string, body: AskAnswer, done: string) => {
    if (disabled || admitted.current || answering.state !== "idle") return;
    admitted.current = true;
    onBusyChange?.(true);
    setAnswering({ state: "busy", key });
    setBlocker(undefined);
    acceptBrief(todo.id, ask.asked_at, body).then(
      (res) => {
        setAnswering({ state: "done", text: res === "handled" ? t("assistant-brief.handled") : res === "recorded" ? t("assistant-brief.recorded_not_delivered") : done });
        onAnswered?.();
        if (res === "handled") void refreshTodos(); // acceptBrief reads them again only when the hub took it
      },
      (e) => {
        admitted.current = false;
        onBusyChange?.(false);
        setAnswering({ state: "idle" });
        // a dialog in the Agent's terminal: said on the card, where the button was pressed, with the way to it
        const b = dialogBlocker(e);
        if (b) setBlocker(b);
        else toast(t("assistant-decisionrow.failed", { error: errorText(e) }), "error");
      },
    );
  };
  // A step that cannot be undone, or that other people will see, takes two presses: the first arms the option.
  const twoStep = ask.why_owner === "irreversible" || ask.why_owner === "visible_to_others";
  const [armed, setArmed] = useState<number | null>(null);
  const terminal = ask.resume_terminal;
  const openTerminal = () => {
    if (terminal) navigate({ name: "session", mid: terminal.machine_id, sid: terminal.session_id, view: "term" });
  };
  const choose = (o: TodoDecisionOption, i: number) => {
    if (terminal && ask.terminal_option === o.label) {
      openTerminal();
      return;
    }
    if (twoStep && armed !== i) {
      setArmed(i);
      return;
    }
    answer(`option:${i}`, { option: o.label }, t("assistant-decisionrow.chosen", { option: o.label }));
  };
  const respond = (r: AskResponse) => answer(`response:${r}`, { response: r }, t("assistant-decisionrow.responded"));

  const items: MenuItem[] = [
    ...options.slice(fit).map((o, i): MenuItem => ({ key: `option:${fit + i}`, label: armed === fit + i ? t("assistant-decisionrow.confirm", { option: o.label }) : o.label, detail: o.leads_to, onSelect: () => choose(o, fit + i) })),
    ...responses.map((r, i): MenuItem => ({ key: `response:${r}`, label: t(RESPONSE_LABEL[r]), detail: t(RESPONSE_DETAIL[r]), divider: i === 0 && fit < options.length, onSelect: () => respond(r) })),
  ];
  const fallback = defaultLine(ask);
  const question = ask.headline || ask.question || ask.verdict;
  const detail = ask.headline && ask.detail;
  const mediaMachine = decisionMachine(todo.agents, ask.asked_at);
  const sourceMachine = useStore(({ assistant }) => {
    const conversation = ask.from?.conversation;
    if (!conversation || !assistant || !sameManager(assistant.manager, todo.manager)) return;
    if (conversation === assistant.main) return assistant.main_machine_id || assistant.machine_id;
    return assistant.conversations.find((row) => row.session_id === conversation)?.machine_id;
  });
  const [expanded, setExpanded] = useState(false);
  useLayoutEffect(() => {
    setExpanded(false);
  }, [todo.id, ask.asked_at]);
  const questionClamp = useClamped<HTMLParagraphElement>(expanded, "y", question);
  const detailClamp = useClamped<HTMLParagraphElement>(expanded, "y", detail);
  const backgroundClamp = useClamped<HTMLParagraphElement>(expanded, "y", ask.background);
  const leadsListRef = useRef<HTMLUListElement>(null);
  const [leadsCut, setLeadsCut] = useState(false);
  const leadsSignature = JSON.stringify(options.map((o) => [o.label, o.leads_to ?? ""]));
  useLayoutEffect(() => {
    const ul = leadsListRef.current;
    if (!ul || expanded) return;
    const measure = () => {
      const items = ul.querySelectorAll<HTMLElement>("[data-decision-leads]");
      let overflow = false;
      for (const el of items) {
        if (el.scrollHeight > el.clientHeight + 1) {
          overflow = true;
          break;
        }
      }
      setLeadsCut(overflow);
    };
    measure();
    const ro = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure);
    ro?.observe(ul);
    return () => ro?.disconnect();
  }, [expanded, leadsSignature]);
  const long = (text?: string) => (text?.length ?? 0) > 2000;
  const canExpand = expanded || (long(question) && questionClamp.cut) || (long(detail) && detailClamp.cut) ||
    (long(ask.background) && backgroundClamp.cut) || leadsCut;

  return (
    <div data-needs-row={rowKey} data-decision-row={ask.why_owner || ""} className="flex min-w-0 flex-col gap-1.5 rounded-control bg-field px-3 py-2.5">
      {!hideTitle && (
        <div className="flex min-w-0 items-center gap-2">
          <button type="button" onClick={open} className="block min-w-0 flex-1 truncate text-left text-[12px] text-ink-2 hover:underline" title={t("assistant-brief.open_row", { title: todo.title })}>
            {todo.title}
          </button>
          <span className="shrink-0 text-xs text-ink-2">{t("assistant-tasks.review_needs_user")}</span>
        </div>
      )}
      <p ref={questionClamp.ref} data-decision-question className={cx("text-[13.5px] font-medium select-text whitespace-pre-wrap [overflow-wrap:anywhere]", !expanded && long(question) && "line-clamp-[30]")}>
        <DecisionContent text={question} mid={mediaMachine} />
      </p>
      {detail && <p ref={detailClamp.ref} data-decision-detail className={cx("text-label whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]", !expanded && long(detail) && "line-clamp-[30]")}>
        <DecisionContent text={detail} mid={mediaMachine} />
      </p>}
      {ask.headline && ask.follow_up_preview && <p data-decision-follow-up className="text-label whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]">{ask.follow_up_preview}</p>}
      <EvidenceLink link={ask.link} todoId={todo.id} />
      {ask.background && (
        <p ref={backgroundClamp.ref} data-decision-background className={cx("text-[12px] whitespace-pre-wrap text-ink-2 [overflow-wrap:anywhere]", !expanded && long(ask.background) && "line-clamp-[30]")}>
          <DecisionContent text={ask.background} sourceText={ask.from?.message} mid={ask.from ? sourceMachine : mediaMachine} />
        </p>
      )}
      {options.length > 0 && (
        <ul ref={leadsListRef} className="flex min-w-0 flex-col gap-0.5 text-[12px] text-ink-2">
          {options.map((o, i) => (
            <li key={i} data-decision-leads className={`[overflow-wrap:anywhere]${expanded ? "" : " line-clamp-2"}`} title={o.leads_to ? t("assistant-decisionrow.leads", { option: o.label, leads: o.leads_to }) : o.label}>
              <span className="font-medium text-ink">{o.label}</span>
              {i === 0 && <RecommendedTag />}
              {o.leads_to ? t("assistant-decisionrow.leads_to", { leads: o.leads_to }) : ""}
            </li>
          ))}
        </ul>
      )}
      {(fallback || ask.cost_of_waiting) && (
        <p className="text-[12px] text-ink-2 [overflow-wrap:anywhere]">
          {fallback && <span data-decision-default={ask.default}>{fallback}</span>}
          {fallback && ask.cost_of_waiting ? t("assistant-decisionrow.separator") : ""}
          {ask.cost_of_waiting && <span data-decision-cost>{t("assistant-decisionrow.cost", { cost: ask.cost_of_waiting })}</span>}
        </p>
      )}
      {ask.visual_evidence?.screenshots?.length ? <DecisionVisualEvidence ask={ask} todo={todo} /> : null}
      {canExpand && (
        <button
          type="button"
          data-decision-expand
          aria-expanded={expanded}
          onClick={() => setExpanded((v) => !v)}
          className="self-start rounded-full text-label text-accent-ink hover:underline"
        >
          {expanded ? t("assistant-decisionrow.show_less") : t("assistant-decisionrow.show_more")}
        </button>
      )}
      {/* held for the briefing (#5803): nothing was pushed for it, which is why it did not ring */}
      {!hideBriefingMark && ask.for_briefing && answering.state !== "done" && !replyDone && <BriefingMark />}
      {ask.response && answering.state !== "done" && !replyDone && (
        <p data-decision-response={ask.response} className="truncate text-[12px] text-ink-2">
          {t("assistant-decisionrow.responded")}
        </p>
      )}
      {terminal && !ask.terminal_option && answering.state === "idle" && !replyDone && (
        <Button tone="secondary" onClick={openTerminal}>{t("assistant-decisionrow.open_terminal")}</Button>
      )}
      {blocker && answering.state === "idle" && !replyDone && (
        <div data-decision-blocked role="alert" className="flex min-w-0 items-center gap-2 rounded-control bg-orange-tint px-2.5 py-1.5 text-label text-orange">
          <span className="min-w-0 flex-1 [overflow-wrap:anywhere]">
            {blocker.dialog ? t("assistant-decisionrow.dialog_open", { dialog: blocker.dialog }) : t("assistant-decisionrow.dialog_open_unnamed")}
          </span>
          {blocker.mid && blocker.sid && (
            <Button tone="secondary" onClick={() => navigate({ name: "session", mid: blocker.mid!, sid: blocker.sid!, view: "term" })} className="shrink-0">
              {t("assistant-decisionrow.open_terminal")}
            </Button>
          )}
        </div>
      )}
      <div
        onPointerDownCapture={holdStickyDuringPointer}
        onMouseDownCapture={holdStickyDuringPointer}
        className={cx("flex min-w-0 flex-col gap-1.5", Boolean(footer) && !replyActive && !pointerInActions && "sticky -bottom-2.5 bg-field")}
      >
      {answering.state === "done" ? (
        <p data-decision-done className="truncate text-[12.5px] text-ink-2" title={answering.text}>
          {answering.text}
        </p>
      ) : (
        <>
          {!replyDone && (options.length > 0 || items.length > 0) && (
            // the padding keeps the buttons' rings and shadows inside what the row clips
            <div ref={row} data-decision-options className="-m-1 flex min-w-0 items-center gap-2 overflow-hidden p-1">
              {options.slice(0, fit).map((o, i) => (
                <Button
                  key={i}
                  tone={i === 0 ? "primary" : "secondary"}
                  busy={busy && answering.key === `option:${i}`}
                  disabled={disabled}
                  title={i === 0 ? t("assistant-decisionrow.choose_recommended", { option: o.label, title: todo.title }) : t("assistant-decisionrow.choose", { option: o.label, title: todo.title })}
                  onClick={() => choose(o, i)}
                  // alone and still wider than the row, the button gives way and cuts its label; it never wraps
                  className={fit === 1 ? "min-w-0 shrink!" : ""}
                >
                  <span data-decision-option={i} data-decision-armed={armed === i ? "" : undefined} className="truncate">
                    {armed === i ? t("assistant-decisionrow.confirm", { option: o.label }) : o.label}
                  </span>
                </Button>
              ))}
              {items.length > 0 && (
                <span data-decision-tail className="flex shrink-0">
                  <IconButton icon="more" label={t("assistant-decisionrow.more")} onClick={menu.open} active={Boolean(menu.anchor)} disabled={disabled} size={32} />
                </span>
              )}
            </div>
          )}
          {replyTarget && (
            <DecisionReply
              key={`${todo.id}:${ask.asked_at}`}
              id={replyId}
              todo={todo}
              ask={ask}
              target={replyTarget}
              admission={admitted}
              disabled={busy || (blocked && !replyBusy)}
              onBusyChange={(next) => {
                setReplyBusyRound((prev) => (next ? ask.asked_at : prev === ask.asked_at ? null : prev));
                onBusyChange?.(next);
              }}
              onUncertainChange={(next) =>
                setReplyUncertainRound((prev) => (next ? ask.asked_at : prev === ask.asked_at ? null : prev))
              }
              onActiveChange={setReplyActive}
              onFocus={() => setBlocker(undefined)}
              onAnswered={() => {
                setReplyDoneRound(ask.asked_at);
                onAnswered?.();
              }}
            />
          )}
        </>
      )}
      {footer}
      </div>
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} side="top" align="right" width={264} items={items} />}
    </div>
  );
}
