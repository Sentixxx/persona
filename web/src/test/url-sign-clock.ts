/**
 * Test helper signing like the hub (#29512): every `POST /api/v1/auth/url-sign` answer carries new numbered signatures
 * (`sig=v1.s1`, `v1.s2`, …) that expire `ttlMs` after the clock at signing (a faked `Date` moves them), so a test can tell
 * an older URL from a newer one and ask whether the one on screen has expired.
 */
export function expiringUrlSign(ttlMs = 5 * 60_000) {
  let n = 0;
  const expiry = new Map<string, number>();
  const fetchStub = (async (input: RequestInfo | URL, init?: RequestInit & { json?: unknown }) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    if (!url.endsWith("/api/v1/auth/url-sign")) return new Response("{}", { status: 404 });
    const raw = (init?.json ?? (typeof init?.body === "string" ? JSON.parse(init.body) : {})) as { urls?: string[] };
    const expiresAt = Date.now() + ttlMs;
    const urls = (raw.urls ?? []).map((u) => {
      const sig = `v1.s${++n}`;
      expiry.set(sig, expiresAt);
      return `${u}${u.includes("?") ? "&" : "?"}sig=${sig}`;
    });
    return new Response(JSON.stringify({ urls, expires_at: new Date(expiresAt).toISOString() }), {
      status: 200,
      headers: { "Content-Type": "application/json" },
    });
  }) as typeof fetch;
  const sigOf = (src: string | null | undefined) => (src ? new URL(src, "http://hub.test").searchParams.get("sig") ?? "" : "");
  return {
    fetch: fetchStub,
    /** The signature in a URL ("" without one). */
    sigOf,
    /** Whether the URL's signature has expired by now (an unknown or missing one counts as expired). */
    expired: (src: string | null | undefined) => (expiry.get(sigOf(src)) ?? -Infinity) <= Date.now(),
  };
}
