import { Suspense, type ReactNode } from "react";
import { lazyPage } from "../../lib/lazy-page";
import { Loading } from "../../ui/atoms";
import { PageBoundary } from "../PageBoundary";
import type { PagedSessionListProps } from "./PagedSessionList";

const List = lazyPage(() => import("./PagedSessionList").then((module) => module.PagedSessionList)) as <T>(props: PagedSessionListProps<T>) => ReactNode;

export function LazyPagedSessionList<T>(props: PagedSessionListProps<T>) {
  return (
    <PageBoundary page={props.path}>
      <Suspense fallback={<Loading />}>
        <List {...props} />
      </Suspense>
    </PageBoundary>
  );
}
