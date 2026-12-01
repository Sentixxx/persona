import { api, ApiError, enc, isNetworkFailure } from "./api";
import { stampedHeaders } from "./manager-choice";
import { refreshTodos } from "./store";

/** How a decision is answered other than by taking its recommendation (#3804): one of its options by its label, or one
 *  of the fixed responses that say the owner cannot answer it as asked. */
export type AskAnswer = { option: string } | { response: string } | { answers: Record<string, string> };

/** The waits before an accept's second and third try (#17431): a restarting hub drops the connection or answers an
 *  empty 502/503 for a moment. None under Vitest. */
const ACCEPT_RETRY_MS = import.meta.env.MODE === "test" ? [0, 0] : [400, 1_200];

/** A failed accept that is no answer from the hub: the connection failed, or something in front of it answered an
 *  empty or non-JSON 502/503/504. A body with the hub's own error is an answer, never tried again. */
function acceptGap(e: unknown): boolean {
  if (isNetworkFailure(e)) return true;
  return e instanceof ApiError && [502, 503, 504].includes(e.status)
    && (!e.isJson || typeof e.body.error !== "string" || e.body.error.trim() === "");
}

/** One accept, tried again only through a gap that is no answer (acceptGap), at most ACCEPT_RETRY_MS.length times. The round (asked_at) makes a repeat safe: the hub takes a round
 *  once, and a repeat of one it took is 409 (handled). The hub's own refusal (accept_not_taken, dialog_open, the store's
 *  503) is an answer and is never repeated. */
async function postAccept(todoId: string, askedAt: string, answer?: AskAnswer, manager?: string): Promise<{ delivered?: string }> {
  for (let tries = 0; ; tries++) {
    try {
      return await api<{ delivered?: string }>(`/todos/${enc(todoId)}/accept`, {
        method: "POST",
        json: { asked_at: askedAt, ...answer },
        headers: stampedHeaders(manager),
      });
    } catch (e) {
      const wait = ACCEPT_RETRY_MS[tries];
      if (wait === undefined || !acceptGap(e)) throw e;
      if (wait > 0) await new Promise((done) => setTimeout(done, wait));
    }
  }
}

/** The Accept button of a `brief` item's task to verify: "accepted" when the hub took it, "recorded" when no Agent could
 *  receive the decision and the supervisor has it, or "handled" when that round is already over (409). Any other failure
 *  throws, since nothing was taken: the Agent's node refusing it (dialog_open: a dialog has its terminal, #7343) is 423
 *  with that code, or a 409 with it from a hub built between the two.
 *  `answer`: a decision's option or fixed response instead of its recommendation. */
export async function acceptBrief(todoId: string, askedAt: string, answer?: AskAnswer, manager?: string): Promise<"accepted" | "recorded" | "handled"> {
  try {
    const res = await postAccept(todoId, askedAt, answer, manager);
    void refreshTodos();
    return res.delivered === "none" ? "recorded" : "accepted";
  } catch (e) {
    if (e instanceof ApiError && e.status === 409 && (!e.code || e.code === "conflict")) return "handled";
    throw e;
  }
}
