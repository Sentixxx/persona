// Preview kind classification and size gates for FileBrowserPanel.
// Imported only inside the lazy-loaded FileBrowserPanel chunk (0 bytes on first screen).

export type MachineFilePreviewKind = "text" | "image" | "video" | "audio" | "pdf" | "binary";

/** Images larger than 10 MiB require an explicit click before loading so huge files do not auto-download. */
export const LARGE_IMAGE_PREVIEW_BYTES = 10 * 1024 * 1024;

/** PDFs larger than 20 MiB require an explicit click before mounting an embedded viewer. */
export const LARGE_PDF_PREVIEW_BYTES = 20 * 1024 * 1024;

const IMAGE_EXTS = new Set([
  "png", "jpg", "jpeg", "gif", "webp", "bmp", "ico", "avif", "heic", "heif", "tif", "tiff", "svg",
]);
const VIDEO_EXTS = new Set(["mp4", "m4v", "mov", "webm", "mkv", "ogv", "avi"]);
const AUDIO_EXTS = new Set(["mp3", "m4a", "aac", "wav", "flac", "ogg", "oga", "opus", "caf", "aiff", "aif"]);

function extOfName(name: string): string {
  const base = name.split(/[\\/]/).pop()?.toLowerCase() ?? "";
  const dot = base.lastIndexOf(".");
  return dot > 0 ? base.slice(dot + 1) : "";
}

function normalizeMime(mime?: string): string {
  return (mime ?? "").split(";", 1)[0].trim().toLowerCase();
}

/**
 * Classifies how FileBrowserPanel should preview a loaded file.
 * Non-binary files stay on the existing UTF-8 text preview / editor path.
 * Binary files classify by authoritative MIME first, with extension fallback when MIME is generic or missing.
 */
export function classifyMachineFilePreview(file: { binary?: boolean; mime?: string; name?: string }): MachineFilePreviewKind {
  if (!file.binary) return "text";
  const mime = normalizeMime(file.mime);
  if (mime.startsWith("image/")) return "image";
  if (mime.startsWith("video/")) return "video";
  if (mime.startsWith("audio/")) return "audio";
  if (mime === "application/pdf") return "pdf";
  if (!mime || mime === "application/octet-stream" || mime === "application/ogg") {
    const ext = extOfName(file.name ?? "");
    if (IMAGE_EXTS.has(ext)) return "image";
    if (VIDEO_EXTS.has(ext)) return "video";
    if (AUDIO_EXTS.has(ext)) return "audio";
    if (ext === "pdf") return "pdf";
  }
  return "binary";
}

/** Filename hint so large media/image/PDF files default to preview mode rather than log tail. */
export function isLikelyMediaFileName(name: string): boolean {
  const ext = extOfName(name);
  return IMAGE_EXTS.has(ext) || VIDEO_EXTS.has(ext) || AUDIO_EXTS.has(ext) || ext === "pdf";
}

export function isLargeImagePreview(size: number): boolean {
  return Number.isFinite(size) && size > LARGE_IMAGE_PREVIEW_BYTES;
}

export function isLargePdfPreview(size: number): boolean {
  return Number.isFinite(size) && size > LARGE_PDF_PREVIEW_BYTES;
}
