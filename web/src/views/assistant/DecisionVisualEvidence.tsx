import { Suspense, useEffect, useState, useSyncExternalStore } from "react";
import { apiBlob, credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { safeWebURL } from "../../lib/format";
import { defaultManager, MANAGER_HEADER } from "../../lib/manager-choice";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { INLINE_SIZE, REMOTE_IMAGES_FEATURE, remoteImageURL, VIEWER_SIZE } from "../../lib/reply-images";
import { hubHas, useStore } from "../../lib/store";
import type { Todo, TodoAsk } from "../../lib/todos";
import { SignedImg } from "../../ui/SignedImg";
import type { ViewerImage } from "../chat/ImageViewer";

const ImageViewer = lazyPage(() => import("../chat/ImageViewer").then((m) => m.ImageViewer));
const ExternalImageConsent = lazyPage(() => import("../../ui/ExternalImageGate").then((m) => m.ExternalImageConsent));

/** Visual evidence shared by the Needs you tray and overview decision rows. */
type EvidenceProps = { ask: TodoAsk; todo: Pick<Todo, "id" | "manager"> };

export function DecisionVisualEvidence({ ask, todo }: EvidenceProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  const manager = todo.manager ?? defaultManager();
  return <DecisionImages key={JSON.stringify([owner, manager, todo.id, ask.asked_at])} ask={ask} todo={todo} owner={owner} manager={manager} />;
}

function DecisionImages({ ask, todo, owner, manager }: EvidenceProps & { owner: string; manager: string }) {
  const through = useStore((state) => hubHas(state.features, REMOTE_IMAGES_FEATURE));
  const [allowed, setAllowed] = useState<Record<number, string>>({});
  const [open, setOpen] = useState<string>();
  const [files, setFiles] = useState<Record<string, string>>({});
  // Image URLs the hub could not serve (deterministic rejection or a transient read failure).
  const [failed, setFailed] = useState<Record<string, boolean>>({});
  const prefix = `/api/v1/todos/${encodeURIComponent(todo.id)}/images/decision-${ask.asked_at}-`;
  const shots = ask.visual_evidence?.screenshots;
  useEffect(() => {
    const controller = new AbortController();
    const urls: string[] = [];
    setFiles({});
    setFailed({});
    for (const shot of shots?.slice(0, 4) ?? []) {
      const path = shot.image_url;
      // The server marks deterministically rejected images unavailable and sends no URL for them.
      if (shot.unavailable || !path) continue;
      if (!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(ask.asked_at) ||
          !path.startsWith(prefix) || !/^[0-3]$/.test(path.slice(prefix.length))) {
        setFailed((previous) => ({ ...previous, [path]: true }));
        continue;
      }
      void apiBlob(path.slice("/api/v1".length), {
        signal: controller.signal,
        tokenOwner: owner,
        headers: { [MANAGER_HEADER]: manager },
      }).then((blob) => {
        if (controller.signal.aborted || credentialOwner() !== owner) return;
        const url = URL.createObjectURL(blob);
        urls.push(url);
        setFiles((previous) => ({ ...previous, [path]: url }));
      }).catch(() => {
        if (controller.signal.aborted || credentialOwner() !== owner) return;
        // A rejected path or a vanished file must leave an explicit marker, not just a bare label (#28548).
        setFailed((previous) => ({ ...previous, [path]: true }));
      });
    }
    return () => {
      controller.abort();
      urls.forEach((url) => URL.revokeObjectURL(url));
    };
  }, [shots, prefix, manager, owner, ask.asked_at]);
  const screenshots = (ask.visual_evidence?.screenshots ?? []).slice(0, 4);
  const entries = screenshots.map((shot, index) => {
    const name = shot.label?.trim() || t("todos.image_label", { n: index + 1 });
    const preview = !shot.unavailable && !shot.image_url ? safeWebURL(shot.preview_url) : undefined;
    const file = !shot.unavailable && shot.image_url ? files[shot.image_url] : undefined;
    const direct = preview && allowed[index] === preview ? preview : file;
    const url = preview && through ? remoteImageURL(preview, VIEWER_SIZE) : direct;
    const thumbnail = preview && through ? remoteImageURL(preview, INLINE_SIZE) : direct;
    return { id: `decision-visual-${index}`, name, preview, url, thumbnail, caption: shot.caption?.trim() };
  });
  if (!screenshots.length) return null;
  const images = entries.flatMap<ViewerImage>(({ id, name, url }) =>
    url ? [{ id, src: url, label: name, name, referrerPolicy: "no-referrer" }] : []);
  const start = images.findIndex((image) => image.id === open);
  const isUnavailable = (shot: (typeof screenshots)[number]) =>
    shot.unavailable === true || (!!shot.image_url && failed[shot.image_url] === true);
  return (
    <section data-decision-visual-evidence aria-label={t("todos.images_section", { count: screenshots.length })} className="flex min-w-0 flex-col gap-1.5 pt-1">
      <span className="text-submeta font-medium text-ink-3">{t("todos.images_section", { count: screenshots.length })}</span>
      <div className="flex min-w-0 flex-wrap gap-2">
        {entries.map(({ id, name, caption, thumbnail, preview }, index) => {
          if (!thumbnail && !preview) return null;
          const label = <>
            <span className="max-w-full truncate text-label font-medium text-ink-2">{name}</span>
            {caption && <span className="max-w-full truncate text-submeta text-ink-3">{caption}</span>}
          </>;
          return thumbnail ? (
            <button key={id} type="button" onClick={() => setOpen(id)} className="group flex w-40 min-w-0 flex-col gap-1 text-left" aria-label={t("todos.image_open", { name })}>
              <SignedImg src={thumbnail} alt={name} referrerPolicy="no-referrer" className="h-24 w-40 rounded-control object-cover ring-1 ring-inset ring-line transition-shadow group-hover:ring-2 group-hover:ring-accent" />
              {label}
            </button>
          ) : preview && (
            <div key={id} className="flex w-40 min-w-0 flex-col gap-1">
              <Suspense fallback={null}>
                <ExternalImageConsent src={preview} alt={name} onAllow={() => setAllowed((previous) => ({ ...previous, [index]: preview }))} />
              </Suspense>
              {label}
            </div>
          );
        })}
      </div>
      {screenshots.map((shot, index) => {
        if (entries[index]?.thumbnail || entries[index]?.preview) return null;
        const name = shot.label?.trim() || t("todos.image_label", { n: index + 1 });
        return (
          <span
            key={`missing-${index}`}
            data-image-unavailable={isUnavailable(shot) ? "true" : undefined}
            className="flex min-w-0 flex-wrap items-baseline gap-x-1.5 text-submeta text-ink-3"
          >
            <span className="truncate">{name}</span>
            {isUnavailable(shot) && (
              <span className="shrink-0 font-medium text-ink-3">{t("todos.image_unavailable")}</span>
            )}
          </span>
        );
      })}
      {start >= 0 && (
        <Suspense fallback={null}>
          <ImageViewer key={images.map((image) => image.id).join(",")} images={images} start={start} onClose={() => setOpen(undefined)} />
        </Suspense>
      )}
    </section>
  );
}
