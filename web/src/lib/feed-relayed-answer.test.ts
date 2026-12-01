// Hub-relayed answers to decision/conclusion/acceptance cards (`routed` with `relay: "answer"`, #19825):
// distinguished from both Persona's own routed instructions (`from: "assistant"`) and user-typed messages, with a
// language-agnostic fallback summary for historical records that predate the structured `answer` field.
import { describe, expect, it } from "vitest";
import { drawnFeed, relayedAnswer, relayedAnswerSummary, sentByPersona, sentTo, shownFeed, takenIn, type FeedItem } from "./feed";

const t0 = new Date(2026, 10, 8, 12, 0, 0).getTime();
const today = new Date(t0 + 3_600_000);
const at = (ms: number) => new Date(t0 + ms).toISOString();
const routed = (id: string, body: Record<string, unknown>, ms = 0): FeedItem => ({
  id, conversation: "c1", at: at(ms), kind: "routed", ref: "t1", body,
});

describe("relayedAnswer (#19825)", () => {
  it("matches only routed entries with relay=answer and without from=assistant", () => {
    const withLabel = routed("r1", { relay: "answer", answer: "Ship PR 1 first", text: "The user chose this option:\nShip PR 1 first\n\nGo on with it." });
    const legacy = routed("r2", { relay: "answer", text: "用户选了这个做法：\n先灰度 10%\n\n照这个接着做。" });
    const userTyped = routed("u1", { text: "顺便看看日志" });
    const persona = routed("p1", { from: "assistant", text: "把内存降下来" });
    const assistantWithRelay = routed("p2", { from: "assistant", relay: "answer", text: "Rework" });
    const answeredCard: FeedItem = { id: "a1", conversation: "c1", at: at(0), kind: "answered", ref: "t1", body: { relay: "answer", answer: "OK" } };

    expect(relayedAnswer(withLabel)).toBe(true);
    expect(relayedAnswer(legacy)).toBe(true);
    expect(relayedAnswer(userTyped)).toBe(false);
    expect(relayedAnswer(persona)).toBe(false);
    expect(relayedAnswer(assistantWithRelay)).toBe(false);
    expect(relayedAnswer(answeredCard)).toBe(false);
  });

  it("keeps sentByPersona, takenIn, sentTo, and drawnFeed semantics unchanged", () => {
    const card: FeedItem = { id: "card", conversation: "c1", at: at(0), kind: "task", ref: "t1" };
    const handoff = routed("handoff", { from: "assistant", text: "Initial handoff" }, 8);
    const relayed = routed("relayed", { relay: "answer", answer: "Option B", text: "The user chose this option:\nOption B\n\nGo on with it." }, 100);
    const userMsg = routed("user", { text: "Also add unit tests" }, 200);
    const feed = [card, handoff, relayed, userMsg];

    expect(sentByPersona(relayed)).toBe(false);
    expect([...takenIn(feed, today)]).toEqual(["handoff"]);
    expect(shownFeed(feed, today).map((i) => i.id)).toEqual(["card", "relayed", "user"]);
    expect(sentTo(feed, "t1").map((i) => i.id)).toEqual(["handoff"]);
    expect(drawnFeed(feed).map((i) => i.id)).toEqual(["card", "handoff", "relayed", "user"]);
  });

  it("prefers the structured answer field when present", () => {
    const item = routed("r1", {
      relay: "answer",
      answer: "Use strategy A: retry with backoff",
      text: "The user chose this option:\nSomething else\n(what it leads to: fast)\n\nGo on with it.",
    });
    expect(relayedAnswerSummary(item)).toBe("Use strategy A: retry with backoff");
  });

  it("extracts concise fallback summaries for historical zh-Hans, en, and ja templates", () => {
    const cases: { name: string; text: string; want: string }[] = [
      // zh-Hans (all 6 relay templates)
      { name: "zh decision_chosen", text: "用户选了这个做法：\n直接全量\n（会带来：全部上线）\n\n照这个接着做。", want: "直接全量" },
      { name: "zh verdict_take", text: "用户选了推荐的做法：\n先灰度 10%\n\n照这个接着做。", want: "先灰度 10%" },
      { name: "zh verdict_default", text: "截止前用户没有回复，按推荐的做法执行（可撤回，用户之后可能改主意）：\n保留重试\n\n照这个接着做。", want: "保留重试" },
      { name: "zh verdict_decided", text: "用户的决定（从飞书回的）：\n先发 Web 端\n\n照这个接着做。", want: "先发 Web 端" },
      { name: "zh verdict_to_agent", text: "用户看了你的结论后的意见（从飞书回的）：\n补一条迁移说明\n\n照这个接着做，最后的回复里重新给结论。", want: "补一条迁移说明" },
      { name: "zh accept_to_agent", text: "用户验收时的意见（从飞书回的）：\n移动端按钮对齐有偏移\n顺便看下暗色模式\n\n照这个改。", want: "移动端按钮对齐有偏移" },
      // en (all 6 relay templates)
      { name: "en decision_chosen", text: "The user chose this option:\nShip PR 1 first\n(what it leads to: clean contract)\n\nGo on with it.", want: "Ship PR 1 first" },
      { name: "en verdict_take", text: "The user took the recommended option:\nRoll out to 10%\n\nGo on with it.", want: "Roll out to 10%" },
      { name: "en verdict_default", text: "The user did not answer by the deadline, so the recommended option is taken by default (it can be undone; they may still change their mind):\nKeep retries\n\nGo on with it.", want: "Keep retries" },
      { name: "en verdict_decided", text: "The user's decision (a reply in Lark):\nSplit into two PRs\n\nGo on with it.", want: "Split into two PRs" },
      { name: "en verdict_to_agent", text: "What the user said about your conclusion (a reply in Lark):\nAdd regression tests\n\nWork on it.", want: "Add regression tests" },
      { name: "en accept_to_agent", text: "What the user said when checking it (a reply in Lark):\nFix header spacing\n\nChange it so.", want: "Fix header spacing" },
      // ja (all 6 relay templates)
      { name: "ja decision_chosen", text: "ユーザーはこの選択肢を選びました：\n案Aで進める\n（結果：コンパクト表示）\n\nこのとおり進めてください。", want: "案Aで進める" },
      { name: "ja verdict_take", text: "ユーザーはおすすめを選びました：\n10%から段階公開\n\nこのとおり進めてください。", want: "10%から段階公開" },
      { name: "ja verdict_default", text: "期限までにユーザーから返信がなかったため、おすすめの方法で進めます（取り消し可能。あとで変更される場合があります）：\nリトライを残す\n\nこれで進めてください。", want: "リトライを残す" },
      { name: "ja verdict_decided", text: "ユーザーの決定（Lark から）：\nServer と Web を先に出す\n\nこのとおり進めてください。", want: "Server と Web を先に出す" },
      { name: "ja verdict_to_agent", text: "ユーザーがあなたの結論に返した意見（Lark から）：\nテストを追加してください\n\nこのとおり続けて。", want: "テストを追加してください" },
      { name: "ja accept_to_agent", text: "ユーザーが確認時に返した意見（Lark から）：\nモバイルの余白を修正\n\nこのとおり直して。", want: "モバイルの余白を修正" },
      // plain single-line text without colon header
      { name: "plain single line", text: "  Go with option B  ", want: "Go with option B" },
    ];
    for (const tc of cases) {
      expect(relayedAnswerSummary(routed(tc.name, { relay: "answer", text: tc.text })), tc.name).toBe(tc.want);
    }
    expect(relayedAnswerSummary(routed("empty", { relay: "answer", text: "  \n  " }))).toBeUndefined();
    expect(relayedAnswerSummary(routed("missing", { relay: "answer" }))).toBeUndefined();
  });
});
