// Package faces without the current-look store: lazy upload/picker chunks use these explicit-persona views without
// importing Persona.ts's module-lifetime hub subscriptions (and its store import cycle).
import { useEffect, useRef, useState, type ReactNode } from "react";
import { personaFiles, type PersonaInfo, type PersonaState } from "../../lib/persona";
import { avatarFile, dotFile, personaFileURL } from "../../lib/persona-media";
import { signURL } from "../../lib/url-sign";
import { cx } from "../../ui/atoms";
import { SignedImg } from "../../ui/SignedImg";
import { MochiFace } from "./MochiFace";
import { useReducedMotion } from "./face-motion";

export async function preload(persona: PersonaInfo): Promise<boolean> {
  const loaded = await Promise.all(personaFiles(persona.manifest).map(async (file) => {
    const signed = await signURL(personaFileURL(persona, file));
    if (!signed) return false;
    return new Promise<boolean>((done) => {
      const image = new Image();
      image.onload = () => done(true);
      image.onerror = () => done(false);
      image.src = signed;
    });
  }));
  return loaded.every(Boolean);
}

/** Whether the page is dark now (the theme's class on <html>), for the dark avatar. */
function useDarkPage(): boolean {
  const read = () => typeof document !== "undefined" && document.documentElement.classList.contains("dark");
  const [dark, setDark] = useState(read);
  useEffect(() => {
    if (typeof MutationObserver === "undefined") return;
    const o = new MutationObserver(() => setDark(read()));
    o.observe(document.documentElement, { attributes: true, attributeFilter: ["class"] });
    return () => o.disconnect();
  }, []);
  return dark;
}

interface FaceProps {
  size: number;
  persona: PersonaInfo | null;
  fallback?: ReactNode;
  className?: string;
  /** False for a card with no package: its own fallback, not the current built-in look. */
  current?: boolean;
}

export default function PackagePersonaFace({ state, ...props }: FaceProps & { state?: PersonaState }) {
  return state === undefined ? <PackagePersonaAvatar {...props} /> : <PackagePersonaDot {...props} state={state} />;
}

function useFaceSource(url: string): { src: string; failed: boolean; onError: () => void } {
  const [at, setAt] = useState<{ url: string; retry?: string; trying?: boolean; failed?: boolean }>({ url });
  const cur = at.url === url ? at : { url };
  if (cur !== at) setAt(cur);
  const onError = () => {
    if (!url || cur.failed || cur.trying) return;
    if (cur.retry) {
      setAt({ url, retry: cur.retry, failed: true });
      return;
    }
    const attempt = { url, trying: true };
    setAt(attempt);
    const settle = (retry?: string) => setAt((current) => current === attempt ? { url, retry, failed: !retry } : current);
    void signURL(url, { fresh: true }).then(
      (signed) => settle(signed || undefined),
      () => settle(),
    );
  };
  return { src: cur.retry ?? url, failed: Boolean(cur.failed), onError };
}

export function PackagePersonaAvatar({ size, persona, fallback, className, current = false }: FaceProps) {
  const dark = useDarkPage();
  const file = persona ? avatarFile(persona.manifest, size * Math.max(2, Math.ceil(typeof devicePixelRatio === "number" ? devicePixelRatio : 2)), dark) : undefined;
  const face = useFaceSource(persona && file ? personaFileURL(persona, file) : "");
  if (!persona || !file || face.failed) return current ? <MochiFace size={size} className={className} /> : <>{fallback}</>;
  return (
    <SignedImg
      src={face.src}
      alt=""
      aria-hidden
      draggable={false}
      onError={face.onError}
      width={size}
      height={size}
      className={cx("shrink-0 rounded-full object-cover", className)}
      style={{ width: size, height: size }}
    />
  );
}

export function PackagePersonaDot({ size, state, persona, fallback, className, current = false }: FaceProps & { state: PersonaState }) {
  const still = useReducedMotion();
  const file = persona ? dotFile(persona.manifest, state) : undefined;
  const face = useFaceSource(persona && file ? personaFileURL(persona, file) : "");
  if (!persona || !file || face.failed) return current ? <MochiFace size={size} state={state} className={className} /> : <>{fallback}</>;
  if (still) return <StillFrame url={face.src} size={size} className={className} onError={face.onError} />;
  return (
    <SignedImg
      src={face.src}
      alt=""
      aria-hidden
      draggable={false}
      onError={face.onError}
      width={size}
      height={size}
      className={cx("shrink-0 object-contain", className)}
      style={{ width: size, height: size }}
    />
  );
}

function StillFrame({ url, size, className, onError }: { url: string; size: number; className?: string; onError: () => void }) {
  const ref = useRef<HTMLCanvasElement>(null);
  useEffect(() => {
    const ac = new AbortController();
    let live = true;
    void signURL(url, { signal: ac.signal })
      .then((signed) => {
        if (!live) return;
        if (!signed) {
          onError();
          return;
        }
        const img = new Image();
        img.onload = () => {
          const c = ref.current;
          if (!live || !c) return;
          const k = Math.max(1, Math.ceil(typeof devicePixelRatio === "number" ? devicePixelRatio : 1));
          c.width = size * k;
          c.height = size * k;
          const g = c.getContext("2d");
          g?.clearRect(0, 0, c.width, c.height);
          g?.drawImage(img, 0, 0, c.width, c.height);
        };
        img.onerror = () => live && onError();
        img.src = signed;
      })
      .catch(() => {
        if (live) onError();
      });
    return () => {
      live = false;
      ac.abort();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [url, size]);
  return <canvas ref={ref} aria-hidden className={cx("shrink-0", className)} style={{ width: size, height: size }} />;
}
