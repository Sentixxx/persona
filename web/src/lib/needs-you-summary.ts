import { latestReview } from "./supervision";
import type { Todo } from "./todos";

function clean(text: string | undefined): string {
  return text?.trim() ?? "";
}

export function needsYouSummary(todo: Pick<Todo, "view" | "supervision" | "check">) {
  const reason = clean(todo.view?.line?.args?.text);
  const review = latestReview(todo.supervision);
  const reviewText = clean(review?.reason) || clean(review?.note);
  const checkText = clean(todo.check?.reason);
  const reviewAt = Date.parse(review?.at ?? "") || 0;
  const checkAt = Date.parse(todo.check?.at ?? "") || 0;
  const conclusion = checkAt > reviewAt ? checkText || reviewText : reviewText || checkText;
  const note = clean(review?.note);
  return { reason, conclusion, note: note === conclusion ? "" : note };
}
