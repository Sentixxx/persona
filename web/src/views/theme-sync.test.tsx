// @vitest-environment jsdom
// Two tabs of the same browser: the theme picked in one shows in the other. The other tab stayed light until it was
// reloaded, and its Settings said 深色 over a light page (they read the stored choice). The language: lib/language-sync.test.ts.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import html from "../../index.html?raw";
import { DARK_TONES, darkToneCanvas, setDarkTone, useDarkTone } from "../ui/dark-tone";

const { mediaListeners } = vi.hoisted(() => {
  const mediaListeners = new Set<() => void>();
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener(_type: string, cb: () => void) { mediaListeners.add(cb); },
    removeEventListener(_type: string, cb: () => void) { mediaListeners.delete(cb); },
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as unknown as typeof window.matchMedia;
  return { mediaListeners };
});
import { setTheme, useTheme } from "./theme";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const darkMeta = () => document.querySelector<HTMLMetaElement>('meta[data-scheme="dark"]')!;

beforeEach(() => {
  localStorage.clear();
  document.documentElement.classList.remove("dark");
  delete document.documentElement.dataset.darkTheme;
  document.head.insertAdjacentHTML("beforeend", '<meta name="theme-color" content="#0b0b0c" data-scheme="dark">');
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  darkMeta().remove();
  localStorage.clear();
});

/** What another tab's choice looks like here: the stored value changed, then the storage event. */
const elsewhere = (key: string | null, value?: string) =>
  act(() => {
    if (key && value !== undefined) localStorage.setItem(key, value);
    window.dispatchEvent(new StorageEvent("storage", { key }));
  });

function Picked() {
  return <span data-theme={useTheme()} data-dark-theme={useDarkTone()} />;
}

describe("a theme picked in another tab", () => {
  it("shows here at once, and Settings here say what the page shows", () => {
    act(() => root.render(<Picked />));
    expect(host.querySelector("span")!.dataset.theme).toBe("system");
    elsewhere("persona.theme", "dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    expect(host.querySelector("span")!.dataset.theme).toBe("dark");
    elsewhere("persona.theme", "light");
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(host.querySelector("span")!.dataset.theme).toBe("light");
  });

  it("ignores other keys, and follows a cleared storage back to the system's (light here)", () => {
    act(() => root.render(<Picked />));
    elsewhere("persona.theme", "dark");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    // another key changing elsewhere leaves the page as it is, though the stored theme says light now
    localStorage.setItem("persona.theme", "light");
    elsewhere("persona.sidebarWidth", "300");
    expect(document.documentElement.classList.contains("dark")).toBe(true);
    // another tab cleared the storage: the event has no key
    localStorage.clear();
    elsewhere(null);
    expect(document.documentElement.classList.contains("dark")).toBe(false);
    expect(host.querySelector("span")!.dataset.theme).toBe("system");
  });

  it("syncs theme changes and cross-tab storage updates to desktop setThemeSource without echoing media events", () => {
    const setThemeSource = vi.fn();
    Object.assign(window, { personaDesktop: { setThemeSource } });
    act(() => root.render(<Picked />));

    act(() => setTheme("dark"));
    expect(setThemeSource).toHaveBeenLastCalledWith("dark");

    act(() => setTheme("light"));
    expect(setThemeSource).toHaveBeenLastCalledWith("light");

    act(() => setTheme("system"));
    expect(setThemeSource).toHaveBeenLastCalledWith("system");

    elsewhere("persona.theme", "dark");
    expect(setThemeSource).toHaveBeenLastCalledWith("dark");

    const callsBeforeMedia = setThemeSource.mock.calls.length;
    mediaListeners.forEach((cb) => cb());
    expect(setThemeSource).toHaveBeenCalledTimes(callsBeforeMedia);

    delete (window as { personaDesktop?: unknown }).personaDesktop;
    expect(() => act(() => setTheme("dark"))).not.toThrow();
  });
});

describe("dark tone preference", () => {
  it("persists independently of the scheme and desktop theme source", () => {
    const setThemeSource = vi.fn();
    vi.stubGlobal("personaDesktop", { setThemeSource });
    try {
      act(() => root.render(<Picked />));
      act(() => setTheme("light"));
      setThemeSource.mockClear();
      act(() => setDarkTone("warm"));
      expect(localStorage.getItem("persona.darkTheme")).toBe("warm");
      expect(localStorage.getItem("persona.theme")).toBe("light");
      expect(document.documentElement.classList.contains("dark")).toBe(false);
      expect(setThemeSource).not.toHaveBeenCalled();
      act(() => setTheme("dark"));
      expect(document.documentElement.dataset.darkTheme).toBe("warm");
      expect(darkMeta().content).toBe(darkToneCanvas("warm"));
      expect(darkMeta().media).toBe("all");
      expect(setThemeSource).toHaveBeenCalledExactlyOnceWith("dark");
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("follows another tab and falls back when its stored choice is invalid or removed", () => {
    act(() => root.render(<Picked />));
    const picked = host.querySelector("span")!;
    expect(picked.dataset.darkTheme).toBe("default");
    elsewhere("persona.darkTheme", "graphite");
    expect(picked.dataset.darkTheme).toBe("graphite");
    expect(document.documentElement.dataset.darkTheme).toBe("graphite");
    expect(darkMeta().content).toBe(darkToneCanvas("graphite"));
    elsewhere("persona.darkTheme", "unknown");
    expect(picked.dataset.darkTheme).toBe("default");
    expect(document.documentElement.dataset.darkTheme).toBeUndefined();
    expect(darkMeta().content).toBe(darkToneCanvas("default"));
    elsewhere("persona.darkTheme", "dimmed");
    localStorage.clear();
    elsewhere(null);
    expect(picked.dataset.darkTheme).toBe("default");
    expect(document.documentElement.dataset.darkTheme).toBeUndefined();
  });
});

describe("dark tone before first paint", () => {
  const bootstrap = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].find(([, script]) => script.includes('"persona.darkTheme"'))![1];

  it.each(DARK_TONES)("applies %s and its browser chrome color before a system-dark app renders", (tone) => {
    const doc = new DOMParser().parseFromString(html, "text/html");
    localStorage.setItem("persona.darkTheme", tone);
    new Function("document", "localStorage", "matchMedia", bootstrap)(doc, localStorage, () => ({ matches: true }));
    expect(doc.documentElement.classList.contains("dark")).toBe(true);
    expect(doc.documentElement.dataset.darkTheme).toBe(tone === "default" ? undefined : tone);
    const meta = doc.querySelector<HTMLMetaElement>('meta[data-scheme="dark"]')!;
    expect(meta.content).toBe(darkToneCanvas(tone));
    expect(meta.getAttribute("media")).toBe("(prefers-color-scheme: dark)");
    if (tone !== "default") expect(doc.documentElement.style.getPropertyValue("--startup-dark-canvas")).toBe(meta.content);
  });

  it("ignores invalid stored tones, including keys inherited by the palette map", () => {
    const doc = new DOMParser().parseFromString(html, "text/html");
    localStorage.setItem("persona.theme", "dark");
    localStorage.setItem("persona.darkTheme", "constructor");
    new Function("document", "localStorage", bootstrap)(doc, localStorage);
    expect(doc.documentElement.classList.contains("dark")).toBe(true);
    expect(doc.documentElement.dataset.darkTheme).toBeUndefined();
    expect(doc.querySelector<HTMLMetaElement>('meta[data-scheme="dark"]')!.content).toBe(darkToneCanvas("default"));
  });
});
