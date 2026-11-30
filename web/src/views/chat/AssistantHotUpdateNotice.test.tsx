import { expect, it } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import AssistantUpdateNotice from "./AssistantUpdateNotice";

it("explains a hot switch without asking everyday users to wait or choose tools", () => {
  const html = renderToStaticMarkup(<AssistantUpdateNotice phase="switching" />);
  expect(html).toContain("更新期间，你可以继续聊天。");
  expect(html).not.toContain("node");
  expect(html).not.toContain("Runner");
});
