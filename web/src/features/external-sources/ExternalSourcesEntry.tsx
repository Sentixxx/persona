import { Suspense, type ReactNode } from "react";
import { t } from "../../i18n";
import { lazyPage } from "../../lib/lazy-page";
import { Loading } from "../../ui/atoms";
import { OverlayBoundary } from "../../views/LazyOverlay";
import type { ExternalSourceConnectionsProps } from "./ExternalSourceConnections";

const Connections = lazyPage(() => import("./ExternalSourceConnections").then((module) => module.ExternalSourceConnections), { listed: false });

/** The existing repository editor renders projected PR and issue links in the same section as explicit bindings. */
export function ExternalSourcesEntry({
  children,
  compactEmpty,
  hideWhenEmpty,
  emptyAs,
  ...props
}: ExternalSourceConnectionsProps & { children?: ReactNode }) {
  const connections = (
    <OverlayBoundary open onClose={() => {}} fallback={<p className="text-meta text-red" role="alert">{t("pageboundary.chunk_body")}</p>}>
      <Suspense fallback={compactEmpty || hideWhenEmpty || emptyAs ? null : <Loading />}>
        <Connections key={JSON.stringify([props.manager, props.kind, props.id])} compactEmpty={compactEmpty} hideWhenEmpty={hideWhenEmpty} emptyAs={emptyAs} {...props} />
      </Suspense>
    </OverlayBoundary>
  );
  return (
    // with `emptyAs`, an empty list and empty children leave nothing here: the section goes with them
    <section className={hideWhenEmpty ? "mt-4 empty:hidden" : compactEmpty ? "mt-4" : emptyAs ? "mt-6 empty:hidden" : "mt-6"} aria-label={t("external-sources.section")}>
      {compactEmpty || hideWhenEmpty ? (
        <>
          {children}
          {connections}
        </>
      ) : (
        <>
          {connections}
          {children}
        </>
      )}
    </section>
  );
}
