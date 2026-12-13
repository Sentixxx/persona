// Tokenless address under /api/ with the page's sub-path (lib/base.ts).
// Media elements sign `/api/v1/...` URLs with short-lived per-resource signatures (`lib/url-sign.ts`); long-lived
// device tokens never go into URLs.
import { BASE } from "./base";

export function isHubApiURL(url: string | undefined): url is string {
  return !!url && (url.startsWith("/api/v1/") || (BASE !== "" && url.startsWith(`${BASE}/api/v1/`)));
}

/** Resolves an `/api/...` media path under the deployment's sub-path without embedding any device token. */
export function withToken(url: string | undefined, _token?: string, base = BASE): string | undefined {
  if (!url) return undefined;
  if (!url.startsWith("/api/")) return url;
  return `${base}${url}`;
}
