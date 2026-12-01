// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  resolveTurnLoadingIcon,
  setTurnLoadingIcon,
  setTurnLoadingSurface,
  TURN_LOADING_ICON_KEY,
  TURN_LOADING_ICONS,
  TURN_LOADING_SURFACE_KEY,
  TURN_LOADING_SURFACES,
  turnLoadingIcon,
  turnLoadingSurface,
  useTurnLoadingIcon,
  useTurnLoadingSurface,
} from "./turn-loading-style";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("turn-loading-style preferences", () => {
  beforeEach(() => {
    localStorage.clear();
    setTurnLoadingIcon("auto");
    setTurnLoadingSurface("plain");
  });

  afterEach(() => {
    vi.restoreAllMocks();
    localStorage.clear();
  });

  it("defaults to auto icon and plain surface without writing localStorage", () => {
    expect(turnLoadingIcon()).toBe("auto");
    expect(turnLoadingSurface()).toBe("plain");
    expect(localStorage.getItem(TURN_LOADING_ICON_KEY)).toBeNull();
    expect(localStorage.getItem(TURN_LOADING_SURFACE_KEY)).toBeNull();
  });

  it("persists non-default icon choices and clears storage when reset to auto", () => {
    for (const icon of TURN_LOADING_ICONS) {
      setTurnLoadingIcon(icon);
      expect(turnLoadingIcon()).toBe(icon);
      if (icon === "auto") expect(localStorage.getItem(TURN_LOADING_ICON_KEY)).toBeNull();
      else expect(localStorage.getItem(TURN_LOADING_ICON_KEY)).toBe(icon);
    }
  });

  it("persists non-default surface choices and clears storage when reset to plain", () => {
    for (const surface of TURN_LOADING_SURFACES) {
      setTurnLoadingSurface(surface);
      expect(turnLoadingSurface()).toBe(surface);
      if (surface === "plain") expect(localStorage.getItem(TURN_LOADING_SURFACE_KEY)).toBeNull();
      else expect(localStorage.getItem(TURN_LOADING_SURFACE_KEY)).toBe(surface);
    }
  });

  it("falls back safely when localStorage holds unknown or corrupted values", () => {
    localStorage.setItem(TURN_LOADING_ICON_KEY, "invalid-icon");
    localStorage.setItem(TURN_LOADING_SURFACE_KEY, "invalid-surface");
    expect(turnLoadingIcon()).toBe("auto");
    expect(turnLoadingSurface()).toBe("plain");
  });

  it("resolves auto to persona for assistant mode and arc for agents mode", () => {
    expect(resolveTurnLoadingIcon("auto", "assistant")).toBe("persona");
    expect(resolveTurnLoadingIcon("auto", "agents")).toBe("arc");
    expect(resolveTurnLoadingIcon("grid", "assistant")).toBe("grid");
    expect(resolveTurnLoadingIcon("pulse", "agents")).toBe("pulse");
  });

  it("notifies hooks across tabs when storage event fires", () => {
    const host = document.createElement("div");
    let root!: Root;
    let seen = "";
    function Probe() {
      const icon = useTurnLoadingIcon();
      const surface = useTurnLoadingSurface();
      seen = `${icon}:${surface}`;
      return createElement("span", null, seen);
    }
    act(() => {
      root = createRoot(host);
      root.render(createElement(Probe));
    });
    expect(seen).toBe("auto:plain");

    localStorage.setItem(TURN_LOADING_ICON_KEY, "ring");
    localStorage.setItem(TURN_LOADING_SURFACE_KEY, "glow");
    act(() => {
      dispatchEvent(new StorageEvent("storage", { key: TURN_LOADING_ICON_KEY }));
      dispatchEvent(new StorageEvent("storage", { key: TURN_LOADING_SURFACE_KEY }));
    });
    expect(seen).toBe("ring:glow");
    act(() => root.unmount());
  });

  it("keeps in-memory fallback active when localStorage throws QuotaExceededError and resets on storage sync", () => {
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
      throw new DOMException("Quota exceeded", "QuotaExceededError");
    });

    const host = document.createElement("div");
    let root!: Root;
    let seen = "";
    function Probe() {
      const icon = useTurnLoadingIcon();
      const surface = useTurnLoadingSurface();
      seen = `${icon}:${surface}`;
      return createElement("span", null, seen);
    }
    act(() => {
      root = createRoot(host);
      root.render(createElement(Probe));
    });
    expect(seen).toBe("auto:plain");

    act(() => {
      setTurnLoadingIcon("grid");
      setTurnLoadingSurface("capsule");
    });
    expect(turnLoadingIcon()).toBe("grid");
    expect(turnLoadingSurface()).toBe("capsule");
    expect(seen).toBe("grid:capsule");

    // Cross-tab storage event clears fallback so persisted storage wins again.
    vi.restoreAllMocks();
    localStorage.setItem(TURN_LOADING_ICON_KEY, "pulse");
    act(() => {
      dispatchEvent(new StorageEvent("storage", { key: TURN_LOADING_ICON_KEY }));
    });
    expect(turnLoadingIcon()).toBe("pulse");
    expect(seen).toBe("pulse:capsule");
    act(() => root.unmount());
  });
});
