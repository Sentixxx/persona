// Drop-in <img> that resolves hub `/api/v1/...` URLs to short-lived single-resource signed URLs.
// Non-hub URLs (data:, blob:, https:, static assets) render immediately on the first frame without touching hooks.
// While signing a hub URL, omitting `src` with empty `alt` sends no network request and preserves layout/attributes.
import { forwardRef, lazy, Suspense, type ComponentPropsWithoutRef } from "react";
import { isHubApiURL } from "../lib/media-url";

const SignedHubImg = lazy(() => import("./SignedHubImg"));

export const SignedImg = forwardRef<HTMLImageElement, ComponentPropsWithoutRef<"img">>(function SignedImg(
  { src, ...rest },
  ref,
) {
  if (!src || !isHubApiURL(src)) return <img ref={ref} src={src} {...rest} />;
  return (
    <Suspense fallback={<img {...rest} alt="" data-sign-pending />}>
      <SignedHubImg ref={ref} src={src} {...rest} />
    </Suspense>
  );
});
