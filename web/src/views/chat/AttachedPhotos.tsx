import { useCallback, useState } from "react";
import { fileDownloadURL, fileThumbURL } from "../../lib/api";
import { getSession } from "../../lib/store";
import { Icon } from "../../ui/icons";
import { SignedImg } from "../../ui/SignedImg";
import { ImageViewer } from "./LazyImageViewer";
import { t } from "../../i18n";

const THUMB_SIZE = 512;

export function lonePicture(ratio?: number) {
  if (!ratio || !Number.isFinite(ratio) || ratio < 0) return { width: 200, height: 200 };
  const aspect = Math.min(3, Math.max(0.5, ratio));
  if (aspect < 1) return { width: Math.round(240 * aspect), height: 240 };
  const width = Math.round(Math.min(320, Math.max(240, 120 * aspect)));
  return { width, height: Math.round(width / aspect) };
}

function Photo({ path, src, single, index, open, fail }: {
  path: string; src?: string; single: boolean; index: number; open: () => void; fail: () => void;
}) {
  const [ratio, setRatio] = useState<number>();
  const measure = useCallback((image: HTMLImageElement | null) => {
    if (image?.naturalWidth && image.naturalHeight) setRatio(image.naturalWidth / image.naturalHeight);
  }, []);
  const { width, height } = single ? lonePicture(ratio) : { width: 96, height: 96 };
  return (
    <button
      type="button"
      onClick={open}
      title={path}
      aria-label={t("chat-attachedphotos.photo", { n: index + 1 })}
      className="block max-w-full shrink-0 overflow-hidden rounded-[10px] bg-field shadow-hairline outline-none transition-transform duration-150 focus-visible:ring-2 focus-visible:ring-accent active:scale-[0.98] motion-reduce:transition-none"
      style={{ width, aspectRatio: `${width} / ${height}` }}
    >
      {src === undefined ? (
        <span className="flex size-full items-center justify-center text-ink-3">
          <Icon name="image" size={18} />
        </span>
      ) : (
        <SignedImg
          ref={single ? measure : undefined}
          src={src}
          alt=""
          loading="lazy"
          decoding="async"
          onLoad={single ? (event) => measure(event.currentTarget) : undefined}
          onError={fail}
          className={single ? "size-full object-contain" : "size-full object-cover"}
        />
      )}
    </button>
  );
}

export interface AttachedPhotosProps {
  paths: string[];
  mid: string;
  sid: string;
  /** An explicit directory skips the default panel's session lookup. */
  cwd?: string;
  /** A panel with its own file resources supplies both resolvers and needs no session lookup. */
  resolveThumbURL?: (path: string, size: number) => string;
  resolveDownloadURL?: (path: string, options: { inline?: boolean }) => string;
}

export function AttachedPhotos({ paths, mid, sid, cwd: controlledCWD, resolveThumbURL, resolveDownloadURL }: AttachedPhotosProps) {
  const [open, setOpen] = useState<number | null>(null);
  // per photo: 0 its thumbnail, 1 the file itself (the machine could not draw a thumbnail), 2 neither
  const [failed, setFailed] = useState<Record<string, number>>({});
  if (!paths.length) return null;
  const cwd = controlledCWD ?? (resolveThumbURL && resolveDownloadURL ? undefined : getSession(mid, sid)?.cwd);
  const thumbURL = (path: string) => resolveThumbURL ? resolveThumbURL(path, THUMB_SIZE) : fileThumbURL(mid, path, cwd, THUMB_SIZE);
  const downloadURL = (path: string) => resolveDownloadURL ? resolveDownloadURL(path, { inline: true }) : fileDownloadURL(mid, path, cwd, { inline: true });
  return (
    <div className="flex flex-wrap justify-end gap-1.5" data-attached-photos>
      {paths.map((path, index) => {
        const tries = failed[path] ?? 0;
        const src = tries === 0 ? thumbURL(path) : tries === 1 ? downloadURL(path) : undefined;
        return (
          <Photo key={`${index}:${src}`} path={path} src={src} single={paths.length === 1} index={index}
            open={() => setOpen(index)}
            fail={() => setFailed((previous) => ({ ...previous, [path]: tries + 1 }))} />
        );
      })}
      {open !== null && (
        <ImageViewer images={paths.map((path) => ({ id: path, src: downloadURL(path) }))} start={open} onClose={() => setOpen(null)} />
      )}
    </div>
  );
}
