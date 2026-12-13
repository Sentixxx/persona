// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "../../lib/api";
import type { PersonaInfo } from "../../lib/persona";
import { resetSignedURLCache } from "../../lib/url-sign";
import { expiringUrlSign } from "../../test/url-sign-clock";
import { PackagePersonaAvatar, PackagePersonaDot } from "./PersonaFaces";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const look = (rev: string) => ({
  id: "claude",
  rev,
  manifest: {
    format: 1,
    id: "claude",
    name: "Claude",
    avatar: { sizes: { "64": "looks/claude/avatar/64.png", "128": "looks/claude/avatar/128.png" } },
    dot: { size: 144, states: { idle: { file: "looks/claude/dot/idle.png" } } },
  },
}) as unknown as PersonaInfo;

let host: HTMLDivElement;
let root: Root;
let sign: ReturnType<typeof expiringUrlSign>;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const dumpling = (el: ParentNode = host) => el.querySelector('svg[viewBox="0 0 1024 1024"]') !== null;
const img = (el: ParentNode = host) => el.querySelector("img");
const fail = async (el: ParentNode = host) => {
  act(() => { img(el)?.dispatchEvent(new Event("error")); });
  await flush();
};

beforeEach(() => {
  vi.useFakeTimers({ now: new Date("2026-12-11T05:00:00Z"), toFake: ["Date"] });
  resetSignedURLCache();
  setToken("tok-test");
  sign = expiringUrlSign();
  vi.stubGlobal("fetch", sign.fetch);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetSignedURLCache();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

describe("the chosen look's face", () => {
  it("signs the file again once after a failed load, then falls back", async () => {
    act(() => root.render(<PackagePersonaAvatar size={32} persona={look("r1")} current />));
    await flush();
    const before = img()?.getAttribute("src");
    await fail();
    expect(dumpling(), "fell back after one failure").toBe(false);
    const retried = img()?.getAttribute("src");
    expect(sign.sigOf(retried)).not.toBe(sign.sigOf(before));
    expect(sign.expired(retried)).toBe(false);
    await fail();
    expect(dumpling(), "falls back after the retry failed too").toBe(true);
  });

  it("drops the fallback when the file URL changes", async () => {
    act(() => root.render(<PackagePersonaAvatar size={32} persona={look("r1")} current />));
    await flush();
    await fail();
    await fail();
    expect(dumpling()).toBe(true);
    act(() => root.render(<PackagePersonaAvatar size={32} persona={look("r2")} current />));
    await flush();
    expect(dumpling(), "kept the fallback for a new file").toBe(false);
    expect(img()?.getAttribute("src")).toContain("rev=r2");
  });

  it("gives the moving dot the same second try", async () => {
    act(() => root.render(<PackagePersonaDot size={16} state="idle" persona={look("r1")} current />));
    await flush();
    const before = img()?.getAttribute("src");
    await fail();
    expect(dumpling(), "fell back after one failure").toBe(false);
    expect(sign.sigOf(img()?.getAttribute("src"))).not.toBe(sign.sigOf(before));
    await fail();
    expect(dumpling()).toBe(true);
  });
});
