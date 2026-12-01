// @vitest-environment jsdom
import { renderToStaticMarkup } from "react-dom/server";
import { beforeAll, describe, expect, it } from "vitest";
import { initI18n } from "../../i18n";
import { readView } from "../../lib/extension-ui";
import type { TurnToolView } from "../../lib/turn-tool-views";
import { loadPages } from "../../lib/lazy-page";
import { NotificationCards, ToolViews } from "./ToolViews";

beforeAll(() => loadPages(), 60_000);

describe("ToolViews", () => {
  it("renders tool views inside owner scopes in compact mode", () => {
    const view = readView({
      title: "Morning Commute",
      sections: [{
        items: [{
          type: "map",
          key: "commute-map",
          alt: "Driving route map",
          markers: [
            { id: "o", lat: 39.9, lon: 116.4, label: "Home", kind: "origin" },
            { id: "d", lat: 39.98, lon: 116.32, label: "Office", kind: "destination" },
          ],
          routes: [{
            id: "r1",
            mode: "driving",
            distance_meters: 12400,
            duration_seconds: 1380,
            selected: true,
            points: [{ lat: 39.9, lon: 116.4 }, { lat: 39.98, lon: 116.32 }],
          }],
        }],
      }],
    });
    const list: TurnToolView[] = [{
      id: "i:call-1#0",
      tool: "Amap · Maps direction driving",
      owner: "chat-tool:m1/s1/i:call-1#0",
      view,
    }];
    const html = renderToStaticMarkup(<ToolViews views={list} />);
    expect(html).toContain("data-tool-views=\"1\"");
    expect(html).toContain("Morning Commute");
    expect(html).toContain("Amap · Maps direction driving");
  });

  it("renders nothing when views list is empty", () => {
    expect(renderToStaticMarkup(<ToolViews views={[]} />)).toBe("");
  });

  it("renders a highlighted notification with chat Markdown and preserved line breaks", () => {
    const html = renderToStaticMarkup(<NotificationCards notifications={[{
      id: "notify-user:call-1",
      title: "Release ready",
      body: "**All checks passed.**\n[Open the report](https://example.com/report)",
    }]} />);
    expect(html).toContain('data-notify-user="notify-user:call-1"');
    expect(html).toContain("bg-accent-tint");
    expect(html).toContain("Release ready");
    expect(html).toContain("<strong>All checks passed.</strong>");
    expect(html).toContain("<br");
    expect(html).toContain('href="https://example.com/report"');
  });

  it("uses a localized title when the notification has none, and draws no empty cards", async () => {
    await initI18n("en");
    const html = renderToStaticMarkup(<NotificationCards notifications={[{ id: "notify-user:call-2", body: "Details" }]} />);
    expect(html).toContain('aria-label="Notifications"');
    expect(html).toContain('aria-label="Notification"');
    expect(html).toContain(">Notification</span>");
    expect(renderToStaticMarkup(<NotificationCards notifications={[]} />)).toBe("");
  });
});
