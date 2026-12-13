// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

const request = vi.hoisted(() => vi.fn());
vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: request }));

import { credentialOwner, setToken } from "./api";
import { initI18n } from "../i18n";
import { translateReply } from "./translate";
import { keepTranslation, keptTranslation, KEPT, KEPT_DAYS, translationStore, visible } from "./reply-translation-memory";

let owner = 0;
beforeEach(async () => {
  await initI18n("en");
  setToken(`test-reply-translation-${++owner}`);
  request.mockReset();
  request.mockResolvedValue({ text: "A translated reply" });
});

describe("remembered reply display", () => {
  const remember = (key: string, shown = true) => keepTranslation({ key, owner: credentialOwner(), text: "Private translation", shown });

  it("persists only a version fingerprint and timestamp and clears both caches on sign-out", () => {
    const key = "Private source";
    const store = translationStore()!;
    const signedIn = credentialOwner();
    remember(key);
    expect(visible(key, signedIn)?.text).toBe("Private translation");
    expect(visible(key, "different-owner")).toBeUndefined();
    expect(keptTranslation(key)).toBe(true);
    expect(localStorage.getItem(store)).toMatch(/^\{"[a-f0-9]{16}":\d+\}$/);
    expect(store).not.toContain("test-reply-translation");
    setToken("");
    expect(localStorage.getItem(store)).toBeNull();
    expect(visible(key, signedIn)).toBeUndefined();
  });

  it("keeps at most 200 choices for 30 days and refreshes a choice at most daily", () => {
    const clock = vi.spyOn(Date, "now");
    const start = Date.now();
    try {
      for (let index = 0; index <= KEPT; index++) {
        clock.mockReturnValue(start + index);
        remember(String(index));
      }
      expect(keptTranslation("0")).toBe(false);
      expect(visible("0", credentialOwner())).toBeUndefined();
      expect(keptTranslation("1")).toBe(true);
      const previous = localStorage.getItem(translationStore()!);
      remember("1");
      expect(localStorage.getItem(translationStore()!)).toBe(previous);
      clock.mockReturnValue(start + 86_400_000 + 1);
      remember("1");
      clock.mockReturnValue(start + KEPT_DAYS * 86_400_000 + KEPT);
      expect(keptTranslation("2")).toBe(false);
      expect(keptTranslation("1")).toBe(true);
      remember("1", false);
      expect(localStorage.getItem(translationStore()!)).toBeNull();
    } finally {
      clock.mockRestore();
    }
  });

  it("handles external edits, corrupt data and storage failures without losing the page's translation", () => {
    const store = translationStore()!;
    remember("reply");
    localStorage.setItem(store, "{");
    expect(keptTranslation("reply")).toBe(false);
    const write = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new DOMException("denied"); });
    try {
      remember("another");
      expect(visible("another", credentialOwner())?.text).toBe("Private translation");
      remember("another", false);
      expect(visible("another", credentialOwner())).toBeUndefined();
    } finally {
      write.mockRestore();
    }
  });
});

describe("reply translation cache", () => {
  it("shares both pending and completed requests without another model call", async () => {
    let resolve!: (value: { text: string }) => void;
    request.mockReturnValue(new Promise((done) => { resolve = done; }));
    const first = translateReply("Original **reply**", "zh-Hans", "assistant");
    expect(translateReply("Original **reply**", "zh-Hans", "assistant")).toBe(first);
    expect(request).toHaveBeenCalledExactlyOnceWith("/translate/message", {
      method: "POST", json: { text: "Original **reply**", target: "zh-Hans" },
      headers: { "X-Persona-Manager": "assistant" },
    });
    resolve({ text: "A translated reply" });
    await expect(first).resolves.toBe("A translated reply");
    await translateReply("Original **reply**", "zh-Hans", "assistant");
    expect(request).toHaveBeenCalledTimes(1);
  });

  it("partitions source edits, target languages, managers and signed-in owners", async () => {
    await translateReply("Original", "en", "assistant");
    await translateReply("Edited", "en", "assistant");
    await translateReply("Original", "ja", "assistant");
    await translateReply("Original", "en", "other-assistant");
    setToken("test-another-owner");
    await translateReply("Original", "en", "assistant");
    expect(request).toHaveBeenCalledTimes(5);
  });

  it("does not cache failures or empty translations, so an explicit retry can succeed", async () => {
    request.mockRejectedValueOnce(new Error("Offline")).mockResolvedValueOnce({ text: " " });
    await expect(translateReply("Original", "en", "assistant")).rejects.toThrow("Offline");
    await expect(translateReply("Original", "en", "assistant")).rejects.toThrow("Translation failed");
    await expect(translateReply("Original", "en", "assistant")).resolves.toBe("A translated reply");
    expect(request).toHaveBeenCalledTimes(3);
  });
});
