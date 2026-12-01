import { describe, expect, it } from "vitest";
import en from "./locales/en/login.json";
import ja from "./locales/ja/login.json";
import zhHans from "./locales/zh-Hans/login.json";

describe("Pairing and browser sign-in settings path copy", () => {
  it("names real per-platform Devices paths in en, zh-Hans, and ja", () => {
    expect(en.phone_step_open).toContain("Advanced › Devices");
    expect(en.phone_step_open).toContain("Advanced › Devices & Pairing › Devices");
    expect(en.qr_hint).toContain("Settings › Advanced › Devices & Pairing › Devices");
    expect(en.qr_hint).toContain("Settings › Devices");
    expect(en.credential_note).toContain("Settings › Advanced › Devices");

    expect(zhHans.phone_step_open).toContain("高级 › 设备");
    expect(zhHans.phone_step_open).toContain("高级 › 设备与配对 › 设备");
    expect(zhHans.qr_hint).toContain("设置 › 高级 › 设备与配对 › 设备");
    expect(zhHans.qr_hint).toContain("设置 › 设备");
    expect(zhHans.credential_note).toContain("设置 › 高级 › 设备");

    expect(ja.phone_step_open).toContain("詳細 › デバイス");
    expect(ja.phone_step_open).toContain("詳細設定 › デバイスとペアリング › デバイス");
    expect(ja.qr_hint).toContain("設定 › 詳細設定 › デバイスとペアリング › デバイス");
    expect(ja.qr_hint).toContain("設定 › デバイス");
    expect(ja.credential_note).toContain("設定 › 詳細 › デバイス");
  });
});
