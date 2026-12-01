import { describe, expect, it } from "vitest";
import {
  classifyMachineFilePreview,
  isLargeImagePreview,
  isLargePdfPreview,
  isLikelyMediaFileName,
  LARGE_IMAGE_PREVIEW_BYTES,
  LARGE_PDF_PREVIEW_BYTES,
} from "./fileMedia";

describe("classifyMachineFilePreview", () => {
  it("keeps non-binary files on the text preview path", () => {
    expect(classifyMachineFilePreview({ binary: false, mime: "text/plain; charset=utf-8", name: "notes.txt" })).toBe("text");
    expect(classifyMachineFilePreview({ binary: false, mime: "application/json", name: "config.json" })).toBe("text");
    expect(classifyMachineFilePreview({ binary: false, mime: "image/svg+xml", name: "icon.svg" })).toBe("text");
    expect(classifyMachineFilePreview({ mime: "text/plain", name: "empty.mp4" })).toBe("text");
  });

  it("classifies binary images by MIME and extension fallback", () => {
    for (const [mime, name] of [
      ["image/png", "photo.png"],
      ["image/jpeg", "shot.jpg"],
      ["image/gif", "anim.gif"],
      ["image/webp", "banner.webp"],
      ["image/avif", "hero.avif"],
      ["IMAGE/PNG; charset=binary", "upper.PNG"],
      ["image/png", "no-extension"],
      ["application/octet-stream", "fallback.jpeg"],
      ["", "fallback.webp"],
    ]) {
      expect(classifyMachineFilePreview({ binary: true, mime, name }), `${mime} / ${name}`).toBe("image");
    }
  });

  it("classifies binary videos by MIME and extension fallback", () => {
    for (const [mime, name] of [
      ["video/mp4", "clip.mp4"],
      ["video/webm", "screen.webm"],
      ["video/quicktime", "recording.mov"],
      ["video/x-m4v", "movie.m4v"],
      ["video/mp2t", "stream.ts"],
      ["video/mp4", "no-ext-recording"],
      ["application/octet-stream", "clip.mp4"],
      ["application/ogg", "clip.ogv"],
    ]) {
      expect(classifyMachineFilePreview({ binary: true, mime, name }), `${mime} / ${name}`).toBe("video");
    }
  });

  it("classifies binary audio by MIME and extension fallback", () => {
    for (const [mime, name] of [
      ["audio/mpeg", "song.mp3"],
      ["audio/mp4", "memo.m4a"],
      ["audio/wav", "sample.wav"],
      ["audio/flac", "lossless.flac"],
      ["audio/ogg", "voice.opus"],
      ["audio/aac", "track.aac"],
      ["application/octet-stream", "memo.m4a"],
      ["application/ogg", "voice.ogg"],
    ]) {
      expect(classifyMachineFilePreview({ binary: true, mime, name }), `${mime} / ${name}`).toBe("audio");
    }
  });

  it("classifies binary PDFs by MIME and extension fallback", () => {
    expect(classifyMachineFilePreview({ binary: true, mime: "application/pdf", name: "report.pdf" })).toBe("pdf");
    expect(classifyMachineFilePreview({ binary: true, mime: "APPLICATION/PDF; version=1.7", name: "doc" })).toBe("pdf");
    expect(classifyMachineFilePreview({ binary: true, mime: "application/octet-stream", name: "manual.pdf" })).toBe("pdf");
  });

  it("keeps non-media binaries on the binary refusal path", () => {
    for (const [mime, name] of [
      ["application/octet-stream", "archive.bin"],
      ["application/zip", "bundle.zip"],
      ["application/wasm", "module.wasm"],
      ["text/html", "corrupt.html"],
      ["application/pdf+xml", "weird.xml"],
      ["", "unknown"],
    ]) {
      expect(classifyMachineFilePreview({ binary: true, mime, name }), `${mime} / ${name}`).toBe("binary");
    }
  });

  it("evaluates media filename hints and large-file preview thresholds", () => {
    expect(isLikelyMediaFileName("clip.M4V")).toBe(true);
    expect(isLikelyMediaFileName("memo.opus")).toBe(true);
    expect(isLikelyMediaFileName("photo.webp")).toBe(true);
    expect(isLikelyMediaFileName("report.pdf")).toBe(true);
    expect(isLikelyMediaFileName("server.log")).toBe(false);
    expect(isLikelyMediaFileName("notes.txt")).toBe(false);

    expect(isLargeImagePreview(LARGE_IMAGE_PREVIEW_BYTES)).toBe(false);
    expect(isLargeImagePreview(LARGE_IMAGE_PREVIEW_BYTES + 1)).toBe(true);
    expect(isLargePdfPreview(LARGE_PDF_PREVIEW_BYTES)).toBe(false);
    expect(isLargePdfPreview(LARGE_PDF_PREVIEW_BYTES + 1)).toBe(true);
  });
});
