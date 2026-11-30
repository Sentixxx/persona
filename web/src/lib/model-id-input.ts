// Only an open model editor explains a typed ID. The launcher and store share the validation rule before the editor opens.
import { t } from "../i18n";
import { cleanModelId, MAX_MODEL_ID_LEN, modelIdProblem, validModelId, type ModelIdProblem } from "./model-id";

/** The reason under the field. */
export function modelIdProblemText(p: ModelIdProblem): string {
  switch (p.kind) {
    case "empty":
      return t("lib-model-id.empty");
    case "start":
      return t("lib-model-id.start");
    case "space":
      return t("lib-model-id.space");
    case "control":
      return t("lib-model-id.control");
    case "character":
      return t("lib-model-id.character", { char: p.char });
    case "too_long":
      return t("lib-model-id.too_long", { max: MAX_MODEL_ID_LEN });
  }
}

/** Why what is typed can't be used, "" while it is empty or fine. */
export function typedModelProblem(text: string): string {
  const id = cleanModelId(text);
  if (!id) return "";
  const p = modelIdProblem(id);
  return p ? modelIdProblemText(p) : "";
}

/** The rule as one line, under a field that is still empty or fine. */
export const modelIdRule = () => t("lib-model-id.rule");

export interface ModelIdSuggestionCandidate {
  id: string;
  name?: string;
}

const hyphenateSlugKey = (text: string) =>
  text.trim().toLowerCase().split(/\s+/).filter(Boolean).join("-");

/** Suggests a valid model ID when `raw` looks like a display name or has outer whitespace (e.g. "GPT-6.2 Sol" -> "gpt-6.2-sol"). */
export function suggestModelId(raw: string, models: ReadonlyArray<ModelIdSuggestionCandidate> = []): string | null {
  if (!raw || validModelId(raw)) return null;
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const lower = trimmed.toLowerCase();
  for (const m of models) {
    const id = m.id?.trim();
    if (!id || !validModelId(id)) continue;
    const name = m.name?.trim();
    if (id.toLowerCase() === lower || (name && name.toLowerCase() === lower)) return id;
  }
  const key = hyphenateSlugKey(trimmed);
  if (key) {
    for (const m of models) {
      const id = m.id?.trim();
      if (!id || !validModelId(id)) continue;
      const name = m.name?.trim();
      if (id.toLowerCase() === key || (name && hyphenateSlugKey(name) === key)) return id;
    }
  }
  if (validModelId(trimmed)) return trimmed;
  return key && key !== trimmed && validModelId(key) ? key : null;
}
