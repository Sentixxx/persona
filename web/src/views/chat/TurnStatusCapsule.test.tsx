// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setTurnLoadingIcon, setTurnLoadingSurface } from "../../lib/turn-loading-style";
import { TurnStatusCapsule, turnCapsule } from "./TurnStatusCapsule";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

describe("TurnStatusCapsule lazy split & rendering", () => {
  beforeEach(() => {
    localStorage.clear();
    setTurnLoadingIcon("auto");
    setTurnLoadingSurface("plain");
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    localStorage.clear();
  });

  it("renders synchronous frame-1 fallback immediately before lazy chunk resolves (with coarse touch-hit when interactive)", () => {
    const statusHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="agents"
        phase="processing"
        label="Processing..."
        meta={<span>12s</span>}
        metaDivider
        metaOpen={false}
        disclosure={<svg data-chev="1" />}
        opens={false}
      />,
    );
    expect(statusHtml).toMatch(/^<div role="status"/);
    expect(statusHtml).not.toContain("<button");
    expect(statusHtml).toContain("Processing...");
    expect(statusHtml).toContain("chat-shimmer");
    expect(statusHtml).not.toContain("12s");
    expect(statusHtml).not.toContain("data-chev");

    const interactiveHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="agents"
        phase="working"
        label="Running git status"
        meta={<span>12s</span>}
        metaDivider
        metaOpen
        disclosure={<svg data-chev="1" />}
        opens
        open={false}
        onClick={() => {}}
      />,
    );
    expect(interactiveHtml).toMatch(/^<button type="button"/);
    expect(interactiveHtml).toContain("touch-hit");
    expect(interactiveHtml).toContain('aria-expanded="false"');
    expect(interactiveHtml).toContain("Running git status");
    expect(interactiveHtml).toContain(">·</span><span>12s</span>");
    expect(interactiveHtml).toContain("data-chev");
  });

  it("renders full TurnStatusCapsuleBody styles, dividers, ARIA hidden slots, and surface attributes once loaded", async () => {
    const { TurnStatusLeading } = await turnCapsule.load();

    const plainHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="assistant"
        phase="working"
        label="Coordinating Agent"
        meta={<span>18s</span>}
        metaDivider
        metaOpen
        disclosure={<svg data-chev="1" />}
        opens
      />,
    );
    expect(plainHtml).toMatch(/^<div role="status"/);
    expect(plainHtml).toContain("turn-capsule");
    expect(plainHtml).toContain('data-surface="plain"');
    expect(plainHtml).toContain('data-expandable="false"');
    expect(plainHtml).toContain('data-lead="avatar"');
    expect(plainHtml).toContain(">·</span><span>18s</span>");

    const hiddenSlotsHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="agents"
        phase="working"
        label="Thinking..."
        meta={<span>18s</span>}
        metaOpen={false}
        disclosure={<svg data-chev="1" />}
        opens={false}
      />,
    );
    expect(hiddenSlotsHtml).toMatch(/data-slot="meta"[^>]*data-open="false"[^>]*aria-hidden="true"/);
    expect(hiddenSlotsHtml).toMatch(/data-slot="chev"[^>]*data-open="false"[^>]*aria-hidden="true"/);

    setTurnLoadingSurface("capsule");
    const capsuleHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="agents"
        phase="working"
        tone="warm"
        label="Editing WorkGroup.tsx"
        meta={<span>18s</span>}
        metaDivider
        metaOpen
        disclosure={<svg data-chev="1" />}
        opens
        open
        onClick={() => {}}
      />,
    );
    expect(capsuleHtml).toMatch(/^<button type="button"/);
    expect(capsuleHtml).toContain('data-surface="capsule"');
    expect(capsuleHtml).toContain('data-expandable="true"');
    expect(capsuleHtml).toContain('data-tone="neutral"');
    expect(capsuleHtml).toContain('data-lead="mark"');
    expect(capsuleHtml).toContain('aria-expanded="true"');
    expect(capsuleHtml).toContain("bg-line");

    const glowHtml = renderToStaticMarkup(
      <TurnStatusCapsule
        mode="assistant"
        phase="working"
        tone="warm"
        surfaceOverride="glow"
        iconOverride="grid"
        label="Reading PRINCIPLES.md"
      />,
    );
    expect(glowHtml).toContain('data-surface="glow"');
    expect(glowHtml).toContain('data-tone="warm"');
    expect(glowHtml).toContain('data-lead="mark"');

    const pulseHtml = renderToStaticMarkup(<TurnStatusLeading mode="agents" phase="working" icon="pulse" />);
    expect(pulseHtml).toContain("turn-pulse-orb");
    expect(renderToStaticMarkup(<TurnStatusLeading mode="agents" phase="processing" icon="ring" />)).toContain("animation:spin");
    expect(renderToStaticMarkup(<TurnStatusLeading mode="assistant" phase="working" icon="persona" />)).toContain("turn-mochi-halo");
  });

  it("rolls verb text for 220ms on label change, skips roll under reduced motion, and ignores bubbled animationend on breath", async () => {
    vi.useFakeTimers();
    await turnCapsule.load();
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(() => ({
      width: 120,
      height: 22,
      top: 0,
      left: 0,
      right: 120,
      bottom: 22,
      x: 0,
      y: 0,
      toJSON: () => ({}),
    }));

    const host = document.createElement("div");
    document.body.append(host);
    const root: Root = createRoot(host);
    try {
      act(() => {
        root.render(
          <TurnStatusCapsule
            mode="agents"
            phase="working"
            surfaceOverride="capsule"
            label="Thinking..."
            breathSignal={1}
            opens
            onClick={() => {}}
          />,
        );
      });

      const button = () => host.querySelector<HTMLButtonElement>("button.turn-capsule")!;
      const verbBox = () => host.querySelector<HTMLElement>(".turn-verb-box")!;

      // Label change triggers 220ms roll, and incrementing breathSignal activates turn-pill-breath.
      act(() => {
        root.render(
          <TurnStatusCapsule
            mode="agents"
            phase="working"
            surfaceOverride="capsule"
            label="Running git status"
            breathSignal={2}
            opens
            onClick={() => {}}
          />,
        );
      });
      expect(verbBox().dataset.rolling).toBe("true");
      expect(verbBox().querySelector(".turn-verb-exit")?.textContent).toBe("Thinking...");
      expect(verbBox().querySelector(".turn-verb-enter")?.textContent).toBe("Running git status");
      expect(button().classList.contains("turn-pill-breath")).toBe(true);

      // Bubbled animationend from child .turn-verb-exit must NOT abort the capsule breath.
      act(() => {
        verbBox().querySelector(".turn-verb-exit")!.dispatchEvent(new Event("animationend", { bubbles: true }));
      });
      expect(button().classList.contains("turn-pill-breath")).toBe(true);

      act(() => {
        vi.advanceTimersByTime(220);
      });
      expect(verbBox().dataset.rolling).toBeUndefined();
      expect(verbBox().querySelector(".turn-verb-exit")).toBeNull();
      expect(button().classList.contains("turn-pill-breath")).toBe(true);

      // Direct animationend on the capsule button clears breath immediately.
      act(() => {
        button().dispatchEvent(new Event("animationend", { bubbles: true }));
      });
      expect(button().classList.contains("turn-pill-breath")).toBe(false);

      // Switching surface to plain mid-breath clears breathing without leaving stale class.
      act(() => {
        root.render(
          <TurnStatusCapsule
            mode="agents"
            phase="working"
            surfaceOverride="capsule"
            label="Editing a.ts"
            breathSignal={3}
            opens
            onClick={() => {}}
          />,
        );
      });
      expect(button().classList.contains("turn-pill-breath")).toBe(true);
      act(() => {
        root.render(
          <TurnStatusCapsule
            mode="agents"
            phase="working"
            surfaceOverride="plain"
            label="Editing a.ts"
            breathSignal={3}
            opens
            onClick={() => {}}
          />,
        );
      });
      expect(button().classList.contains("turn-pill-breath")).toBe(false);

      // Reduced motion snaps directly without mounting overlapping .turn-verb-exit.
      vi.stubGlobal("matchMedia", vi.fn(() => ({
        matches: true,
        media: "(prefers-reduced-motion: reduce)",
        addEventListener: () => {},
        removeEventListener: () => {},
      })));
      act(() => {
        root.render(
          <TurnStatusCapsule
            mode="agents"
            phase="working"
            surfaceOverride="plain"
            label="Reading b.ts"
            breathSignal={3}
            opens
            onClick={() => {}}
          />,
        );
      });
      expect(verbBox().dataset.rolling).toBeUndefined();
      expect(verbBox().querySelector(".turn-verb-exit")).toBeNull();
      expect(verbBox().textContent).toBe("Reading b.ts");
    } finally {
      vi.unstubAllGlobals();
      act(() => root.unmount());
      host.remove();
    }
  });
});
