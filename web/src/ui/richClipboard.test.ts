// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { clipboardHtml } from "./richClipboard";
import { markdownClipboardHtml, transcriptClipboardHtml } from "./clipboardMarkdownHtml";

describe("clipboard HTML", () => {
  it("keeps nested Markdown and removes query credentials from the formatted reply", () => {
    const html = markdownClipboardHtml("## Checklist\n\n> 3. **Check** the draft\n>    - Use `review` first\n> 4. Open [guide](https://example.com/guide?lang=en&token=sample&sig=sample)");
    expect(html).toMatch(/<h2>Checklist<\/h2>[\s\S]*<blockquote>[\s\S]*<ol start="3">[\s\S]*<strong>Check<\/strong>[\s\S]*<ul>[\s\S]*<code>review<\/code>/);
    expect(html).toContain('href="https://example.com/guide?lang=en"');
    expect(html).not.toMatch(/token=|sig=/);
  });

  it("keeps user messages literal and renders only the reply in a transcript", () => {
    const html = transcriptClipboardHtml([
      { id: "question", author: "Me", role: "user", text: "**raw**\n<img>", images: [] },
      { id: "reply", author: "Persona", role: "persona", text: "**formatted**", images: [] },
    ]);
    expect(html).toContain("<p>**raw**<br>&lt;img&gt;</p>");
    expect(html).toContain("<p><strong>formatted</strong></p>");
  });

  it("keeps document structure and drops chrome, temporary URL credentials and active markup", () => {
    const html = clipboardHtml(`
      <section class="chat" data-layout="card">
        <button>Copy</button><span aria-hidden="true">decoration</span>
        <div data-code-bar>sh</div><p hidden>not shown</p>
        <ol start="4"><li><strong>Run</strong> <code role="button">check</code></li></ol>
        <a href="./guide?lang=en&amp;TOKEN=sample&amp;sig=sample#intro" data-viewer="local">Read the guide</a>
        <img alt="Diagram" src="https://example.com/img?width=200&amp;sig=sample" srcset="https://example.com/img?token=sample 2x">
        <iframe src="https://example.com/"></iframe>
        <a href="javascript:void(0)">Bad link</a>
      </section>
    `);
    const root = document.createElement("template");
    root.innerHTML = html;
    expect(root.content.querySelector("ol")?.outerHTML).toBe('<ol start="4"><li><strong>Run</strong> <code>check</code></li></ol>');
    const [guide, badLink] = root.content.querySelectorAll("a");
    expect(guide.getAttribute("href")).toBe("./guide?lang=en#intro");
    expect(badLink.hasAttribute("href")).toBe(false);
    expect(root.content.querySelector("img")?.getAttribute("src")).toBe("https://example.com/img?width=200");
    expect(html).not.toMatch(/button|aria-hidden|data-code-bar|decoration|not shown|sample|srcset|iframe/);
  });
});
