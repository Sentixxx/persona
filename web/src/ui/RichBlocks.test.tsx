import { renderToStaticMarkup } from "react-dom/server";
import { beforeAll, describe, expect, it } from "vitest";
import { t } from "../i18n";
import { Markdown, RichBlock } from "./Markdown";
import { metricColumns, parseMetrics, parseSteps, toneOf, trendOf } from "./RichBlocks";

const draw = (text: string, streaming?: boolean) => renderToStaticMarkup(<Markdown text={text} streaming={streaming} />);

describe("parseSteps", () => {
  it("reads each state marker, with or without a list marker", () => {
    expect(parseSteps("- [x] One\n* [X] Two\n1. [~] Three\n[*] Four\n+ [!] Five\n2) [ ] Six")).toEqual([
      { status: "done", title: "One", note: "" },
      { status: "done", title: "Two", note: "" },
      { status: "active", title: "Three", note: "" },
      { status: "active", title: "Four", note: "" },
      { status: "error", title: "Five", note: "" },
      { status: "todo", title: "Six", note: "" },
    ]);
  });

  it("splits the note at the first unescaped bar and unescapes \\|", () => {
    expect(parseSteps("- [x] Build a \\| b | took `2m` | really")).toEqual([{ status: "done", title: "Build a | b", note: "took `2m` | really" }]);
  });

  it("skips lines that do not read and blank lines", () => {
    expect(parseSteps("Plan:\n\n- [x] Done\n- [?] Unknown\n- [ ]\n- [ ] | note only\n- [~] Next")).toEqual([
      { status: "done", title: "Done", note: "" },
      { status: "active", title: "Next", note: "" },
    ]);
  });

  it("is null when no line reads", () => {
    expect(parseSteps("")).toBeNull();
    expect(parseSteps("just some code\nconst x = [1];")).toBeNull();
    expect(parseSteps("- [x")).toBeNull();
  });
});

describe("parseMetrics", () => {
  it("reads label, value and an optional (delta), neutral unless its author says good or bad", () => {
    expect(parseMetrics("Revenue: $12.4k (+8% good)\n- Errors: 3 (-2 GOOD)\nUptime: 99.9%\nLatency：120 ms (−5 ms)\np95: 120 ms (+4 ms bad)\nSame: 4 (0)")).toEqual([
      { label: "Revenue", value: "$12.4k", delta: "+8%", trend: "up", tone: "good" },
      { label: "Errors", value: "3", delta: "-2", trend: "down", tone: "good" },
      { label: "Uptime", value: "99.9%", delta: "", trend: "flat", tone: "neutral" },
      { label: "Latency", value: "120 ms", delta: "−5 ms", trend: "down", tone: "neutral" },
      { label: "p95", value: "120 ms", delta: "+4 ms", trend: "up", tone: "bad" },
      { label: "Same", value: "4", delta: "0", trend: "flat", tone: "neutral" },
    ]);
  });

  it("takes the tone only from a last word good or bad", () => {
    expect(toneOf("+2 good")).toEqual(["+2", "good"]);
    expect(toneOf(" -1 Bad ")).toEqual(["-1", "bad"]);
    expect(toneOf("+2 goodish")).toEqual(["+2 goodish", "neutral"]);
    expect(toneOf("+2 notgood")).toEqual(["+2 notgood", "neutral"]);
    expect(toneOf("good +2")).toEqual(["good +2", "neutral"]);
    // a delta that was only a tone word shows nothing
    expect(parseMetrics("Mood: fine (good)")).toEqual([{ label: "Mood", value: "fine", delta: "", trend: "flat", tone: "neutral" }]);
  });

  it("keeps colons after the first in the value", () => {
    expect(parseMetrics("Started: 12:30")).toEqual([{ label: "Started", value: "12:30", delta: "", trend: "flat", tone: "neutral" }]);
  });

  it("is null for code and other text", () => {
    expect(parseMetrics("")).toBeNull();
    expect(parseMetrics("a:b\nhttp://x\nno colon here\n: empty label")).toBeNull();
  });

  it("colors only by the leading sign", () => {
    expect(trendOf("+1")).toBe("up");
    expect(trendOf(" -1")).toBe("down");
    expect(trendOf("better")).toBe("flat");
    expect(trendOf("1 more")).toBe("flat");
  });

  it("lays out columns by count", () => {
    expect([1, 2, 3, 4, 5, 6, 7, 9].map(metricColumns)).toEqual([1, 2, 3, 4, 3, 3, 4, 4]);
  });
});

describe("Markdown ```steps and ```metrics", () => {
  beforeAll(async () => { await RichBlock.preload(); });
  it("draws every step state with its accessible label", () => {
    const html = draw("```steps\n- [x] Read `logs` | 2 files\n- [~] Fix\n- [!] Deploy | waiting on CI\n- [ ] Note\n```\n");
    expect(html).toContain('data-rich-block="steps"');
    for (const [status, key] of [["done", "step_done"], ["active", "step_active"], ["error", "step_error"], ["todo", "step_todo"]] as const) {
      expect(html).toContain(`data-status="${status}"`);
      expect(html).toContain(`aria-label="${t(`ui-markdown.${key}`)}"`);
    }
    expect(html).toContain("<code>logs</code>");
    expect(html).toContain("waiting on CI");
    expect(html).not.toContain("code-block");
  });

  it("draws metric tiles: deltas neutral unless marked, an arrow by sign, the tone word hidden but read out", () => {
    const html = draw("```metrics\nRevenue: $12.4k (+8%)\nErrors: 3 (-2 good)\np95: 120 ms (+4 ms bad)\nUptime: 99.9%\n```\n");
    expect(html).toContain('data-rich-block="metrics"');
    expect(html).toContain("@md:grid-cols-4");
    const delta = (tone: string, trend: string) => new RegExp(`<span class="[^"]*${tone === "good" ? "text-green" : tone === "bad" ? "text-red" : "text-ink-3"}[^"]*" data-tone="${tone}" data-trend="${trend}">`);
    expect(html).toMatch(delta("neutral", "up"));
    expect(html).toMatch(delta("good", "down"));
    expect(html).toMatch(delta("bad", "up"));
    // no colored delta without a marker, and the marker word itself is not drawn
    expect(html.match(/data-tone="neutral"/g)).toHaveLength(1);
    expect(html).not.toMatch(/>-2 good|\+4 ms bad/);
    expect(html).toContain(`<span class="sr-only"> (${t("ui-markdown.metric_good")})</span>`);
    expect(html).toContain(`<span class="sr-only"> (${t("ui-markdown.metric_bad")})</span>`);
    // the arrow is neutral and silent; a flat delta has none
    expect(html.match(/aria-hidden="true" class="self-center text-ink-3"/g)).toHaveLength(3);
    expect(html).toContain("99.9%");
  });

  it("falls back to the code block when nothing reads", () => {
    for (const lang of ["steps", "metrics"]) {
      const html = draw("```" + lang + "\nnot a row\n```\n");
      expect(html).not.toContain("data-rich-block");
      expect(html).toContain("code-block");
      expect(html).toContain("not a row");
    }
  });

  it("an unfinished fence while streaming stays code, then draws once a row reads", () => {
    expect(() => draw("Plan:\n```steps\n- [", true)).not.toThrow();
    expect(draw("Plan:\n```steps\n- [", true)).not.toContain("data-rich-block");
    expect(draw("Plan:\n```steps\n- [x] One\n- [ ] Tw", true)).toContain('data-rich-block="steps"');
    expect(draw("```metrics\nRevenue", true)).not.toContain("data-rich-block");
  });
});
