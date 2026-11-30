// @vitest-environment jsdom
// The composer's lazy saved-prompt catalog must not start after its last interested consumer has gone (#15422).
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

describe("the saved-prompt lazy lifecycle", () => {
  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  });
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("does not start after the last interested composer unmounts", async () => {
    const module = await import("./saved-prompts");
    const starts = vi.spyOn(module, "startSavedPrompts");
    const { useSavedPromptRows } = await import("./saved-prompt-rows");
    function Rows() {
      useSavedPromptRows(true);
      return null;
    }
    const root = createRoot(document.createElement("div"));
    // Render and unmount as two synchronous acts in one task. The hook attaches its start guard to the chunk promise's
    // `.then`, a microtask reaction that cannot run between these two calls, so the effect cleanup has already flipped
    // `live`/`interested` when the cached chunk's arrival is observed below. Under vitest 4.1 an already-loaded dynamic
    // import settles inside the *async* render act, so the continuation used to fire while the composer was still
    // interested and the assertion saw the legitimate mounted start instead of the post-unmount guard this test names.
    act(() => root.render(<Rows />));
    act(() => root.unmount());
    // Drain the chunk arrival (and its guard) after teardown, inside act.
    await act(async () => { await import("./saved-prompts"); });
    expect(starts).not.toHaveBeenCalled();
  });

  it("starts when the chunk arrives with a composer still interested", async () => {
    const module = await import("./saved-prompts");
    const starts = vi.spyOn(module, "startSavedPrompts");
    const { useSavedPromptRows } = await import("./saved-prompt-rows");
    function Rows() {
      useSavedPromptRows(true);
      return null;
    }
    const root = createRoot(document.createElement("div"));
    await act(async () => root.render(<Rows />));
    await act(async () => { await import("./saved-prompts"); });
    expect(starts).toHaveBeenCalledTimes(1);
    await act(async () => root.unmount());
  });
});
