// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../i18n";
import type { Todo } from "../lib/todos";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const api = vi.fn(async (_path: string, _init?: unknown): Promise<unknown> => ({}));
const imagePayload = vi.hoisted(() => vi.fn<(file: File) => Promise<{ mime: string; data: string }>>());
const launched = vi.hoisted(() => vi.fn());
vi.mock("../lib/api", async (orig) => ({ ...(await orig<typeof import("../lib/api")>()), api: (path: string, init?: unknown) => api(path, init) }));
vi.mock("../lib/attachments", async (orig) => ({ ...(await orig<typeof import("../lib/attachments")>()), imagePayload: (file: File) => imagePayload(file) }));
vi.mock("../lib/new-agent", async (orig) => ({ ...(await orig<typeof import("../lib/new-agent")>()), launchAgent: (input: unknown) => { launched(input); return "local-image-todo"; } }));

const { getState } = await import("../lib/store");
const { TodosView } = await import("./Todos");
const { NewTodoDialog } = await import("../features/todos/dialogs/lazy-dialogs");
await NewTodoDialog.preload();
const { imagePayload: readPayload } = await vi.importActual<typeof import("../lib/attachments")>("../lib/attachments");

// jsdom's Blob has no arrayBuffer() (the header and the prepared picture are read with it)
Blob.prototype.arrayBuffer ??= function (this: Blob) {
  return new Promise<ArrayBuffer>((ok, fail) => {
    const r = new FileReader();
    r.onload = () => ok(r.result as ArrayBuffer);
    r.onerror = () => fail(r.error);
    r.readAsArrayBuffer(this);
  });
};
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const now = new Date().toISOString();
const existing = { id: "t1", title: "Existing", created_at: now, updated_at: now, agents: [] } as unknown as Todo;
let host: HTMLDivElement;
let root: Root;
const before = { ...getState() };
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const seed = (patch: Record<string, unknown>) => Object.assign(getState() as unknown as Record<string, unknown>, patch);
const dialog = () => document.querySelector<HTMLElement>("[role=dialog]")!;
const button = (label: string, within: ParentNode = document) => [...within.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);
const posts = () => api.mock.calls.filter(([path, init]) => path === "/todos" && (init as { method?: string })?.method === "POST");
const bodies = () => posts().map(([, init]) => (init as { json: Record<string, unknown> }).json);
const opOf = ([, init]: (typeof api.mock.calls)[number]) => new Headers((init as RequestInit).headers).get("X-Persona-Op-Id");
const write = async (el: HTMLInputElement | HTMLTextAreaElement, value: string) => act(async () => {
  Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
});
const preparing = () => document.querySelector("[data-testid=todo-images-preparing]");
const until = async (ok: () => boolean) => {
  for (let i = 0; i < 400 && !ok(); i++) await act(async () => { await new Promise((r) => setTimeout(r, 5)); });
  expect(ok()).toBe(true);
};
/** Picks `files` and leaves them being made ready. */
const pickNow = async (files: File[]) => {
  const input = dialog().querySelector<HTMLInputElement>('input[type=file][accept*="image"]');
  expect(input, "image picker in New to-do").toBeTruthy();
  await act(async () => {
    Object.defineProperty(input!, "files", { value: files, configurable: true });
    input!.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await flush();
};
/** Picks `files` and waits until each is attached or refused. */
const pick = async (files: File[]) => {
  await pickNow(files);
  await until(() => !preparing());
};
const openNew = async () => {
  await act(async () => button(t("todos.new_todo"))!.click());
  await flush();
  await write(dialog().querySelector<HTMLInputElement>("input[type=text]")!, "Fix the screenshot");
  await write(dialog().querySelector("textarea")!, "Keep this explanation");
};
/** A synthetic PNG: its signature and IHDR for `width` × `height`, then `size` bytes in all (at least the name's). */
const png = (name: string, width = 2, height = 3, size = 0) => {
  const head = new Uint8Array(33);
  head.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 13, 0x49, 0x48, 0x44, 0x52]);
  new DataView(head.buffer).setUint32(16, width);
  new DataView(head.buffer).setUint32(20, height);
  return new File([head, name, new Uint8Array(Math.max(0, size - 33 - name.length))], name, { type: "image/png" });
};
const file = (name: string) => png(name);
beforeEach(async () => {
  await initI18n("en");
  api.mockReset();
  imagePayload.mockReset();
  // a File the dialog sends is read here as its name; a canvas's blob that fitPicture reads is read as it is
  imagePayload.mockImplementation(async (f) => (f instanceof File ? { mime: f.type, data: btoa(`bytes:${f.name}`) } : readPayload(f)));
  launched.mockReset();
  api.mockImplementation(async (path, init) => {
    const method = (init as { method?: string })?.method;
    if (path === "/todos" && method === "POST") {
      const body = (init as { json: Record<string, unknown> }).json;
      const images = (body.images as { id: string; mime: string }[] | undefined)?.map((img) => ({ id: img.id, mime: img.mime, width: 2, height: 3, url: `/api/v1/todos/t2/images/${img.id}` }));
      return { todo: { ...existing, id: "t2", title: body.title, notes: body.notes, images } };
    }
    if (path === "/todos") return { todos: [existing] };
    if (path.endsWith("/launchers")) return { launchers: [] };
    if (path.endsWith("/decisions")) return { decisions: [] };
    return {};
  });
  seed({ todos: [existing], todosLoaded: true, sessions: {}, interactions: [], answered: {}, features: ["todo_images"], machines: [{ id: "m1", name: "Remote box", online: true }] });
  let objectURL = 0;
  URL.createObjectURL = vi.fn(() => `blob:todo-${++objectURL}`);
  URL.revokeObjectURL = vi.fn();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => root.render(<TodosView selectedId="t1" />));
  await flush();
});
afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  document.body.innerHTML = "";
  seed(before);
  vi.restoreAllMocks();
});

describe("New to-do images", () => {
  it("previews, removes, and saves the selected image atomically without starting an Agent", async () => {
    await openNew();
    await pick([file("first.png"), file("second.png")]);
    expect([...dialog().querySelectorAll("img")].map((img) => img.alt)).toEqual(["first.png", "second.png"]);
    // each opens full size before the to-do is created (#26878)
    expect(dialog().querySelectorAll(`button[aria-label="${t("ui-viewableattachmenttray.open", { name: "first.png" })}"], button[aria-label="${t("ui-viewableattachmenttray.open", { name: "second.png" })}"]`)).toHaveLength(2);
    const removes = [...dialog().querySelectorAll("button")].filter((b) => (b.getAttribute("aria-label") ?? b.textContent ?? "").includes(t("todos.remove")));
    expect(removes.length).toBe(2);
    await act(async () => removes[0].click());
    await flush();
    expect([...dialog().querySelectorAll("img")].map((img) => img.alt)).toEqual(["second.png"]);
    await act(async () => button(t("todos.create"), dialog())!.click());
    await flush();
    expect(bodies()).toHaveLength(1);
    expect(bodies()[0]).toMatchObject({ title: "Fix the screenshot", notes: "Keep this explanation", images: [{ mime: "image/png", data: btoa("bytes:second.png") }] });
    expect(JSON.stringify(bodies()[0])).not.toContain("/Users/");
    expect(opOf(posts()[0])).toMatch(/^[0-9a-f-]{36}$/);
    expect(launched).not.toHaveBeenCalled();
  });
});
