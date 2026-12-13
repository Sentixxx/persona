// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { messagePick } from "../../lib/message-pick";
import type { Item } from "../../lib/types";
import { Thumb } from "./AttachedPhotos";
import ExportImage from "./ExportImage";
import { TurnImages } from "./TurnImages";

const picture: Item = { id: "one#1", seq: 1, role: "user", kind: "image", image: { mime: "image/png", data: "cGljdHVyZQ==" } };
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it.each(["thumb", "strip"])("measures a %s without metadata from its loaded pixels", (mode) => {
  act(() => root.render(mode === "thumb" ? <Thumb item={picture} mid="main" sid="chat" /> :
    <TurnImages images={[{ key: picture.id, item: picture, label: "Screenshot", source: "screenshot" }]} mid="main" sid="chat" />));
  const button = host.querySelector("button")!;
  const before = Number.parseFloat(button.style.width);
  const image = button.querySelector("img")!;
  Object.defineProperties(image, { naturalWidth: { value: 1200 }, naturalHeight: { value: 400 } });
  act(() => image.dispatchEvent(new Event("load")));
  expect(Number.parseFloat(button.style.width)).toBeGreaterThan(before);
  expect(image.classList.contains("object-contain")).toBe(true);
});

it("uses a cached portrait's size until the source changes", () => {
  const complete = vi.spyOn(HTMLImageElement.prototype, "complete", "get").mockReturnValue(true);
  vi.spyOn(HTMLImageElement.prototype, "naturalWidth", "get").mockReturnValue(400);
  vi.spyOn(HTMLImageElement.prototype, "naturalHeight", "get").mockReturnValue(800);
  act(() => root.render(<Thumb item={picture} mid="main" sid="chat" />));
  expect(host.querySelector("button")!.style.aspectRatio).toBe("0.5");
  complete.mockReturnValue(false);
  const replacement = { ...picture, image: { mime: "image/png", data: "bmV3" } };
  act(() => root.render(<Thumb item={replacement} mid="main" sid="chat" />));
  expect(host.querySelector("button")!.style.aspectRatio).toBe("1");
});

it.each([1, 2])("preserves a lone screenshot and keeps multi-image exports compact (%i)", async (count) => {
  const images = Array.from({ length: count }, (_, index) => ({ ...picture, id: `photo-${index}` }));
  const chat = { mid: "main", sid: "chat", assistant: false, title: "Chat", items: images };
  const picks = [{ itemId: "question", text: "Pictures", isUser: true, images }];
  await act(async () => root.render(<ExportImage request={{ chat, with: picks, without: picks }} pick={messagePick()} onClose={() => {}} />));
  const drawn = document.querySelectorAll("[data-export-block] img");
  expect(drawn).toHaveLength(count);
  expect(drawn[0].classList.contains("object-contain")).toBe(count === 1);
  expect(drawn[0].classList.contains("size-24")).toBe(count > 1);
});
