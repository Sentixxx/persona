import {
  type AssistantSessionAdapter,
  type ExecutionPoolSummary,
  type SessionTreeListCounts,
  type SessionTreeView,
} from "./contracts";

/** The Session an embedded board shows (the chat's own "Board" tab). */
export interface SessionTreeRefreshTarget {
  mid: string;
  sid: string;
}

/** Where a refresh writes its results; the workspace passes its React state setters. */
export interface SessionTreeRefreshSink {
  applyForest(trees: SessionTreeView[], counts: SessionTreeListCounts | undefined, includeDormant: boolean): void;
  applyDirect(view: SessionTreeView | null): void;
  applyPools(pools: ExecutionPoolSummary[]): void;
  setLoading(loading: boolean): void;
  setError(message: string | null): void;
}

type RefreshResult = SessionTreeView[] | null;

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err);
}

/**
 * Loads what the Session tree workspace shows and keeps slow or overlapping loads from fighting each other.
 *
 * - An embedded board waits only for its own subtree (`getTree`). The whole live forest is fetched in the
 *   background, and only once something on the board needs it (`wantForest`, e.g. the reparent picker).
 * - Execution pools never block the first paint; a failed pools load keeps the previous list.
 * - A failed background refresh keeps the last good subtree instead of clearing it ("node not found").
 * - Every refresh takes a generation number; a response from an older generation is dropped, so a slow
 *   earlier request never overwrites a newer one.
 * - Background refreshes coalesce: while one is in flight, further requests share a single follow-up run.
 */
export class SessionTreeRefresher {
  private generation = 0;
  private disposed = false;
  private inflight: Promise<RefreshResult> | null = null;
  private queued: Promise<RefreshResult> | null = null;
  private poolsInflight = false;
  private forestGeneration = 0;
  private forestInflight: { includeDormant: boolean } | null = null;
  private forestRequested = false;
  private lastDirect: SessionTreeView | null = null;

  constructor(
    private readonly adapter: AssistantSessionAdapter,
    private readonly target: SessionTreeRefreshTarget | undefined,
    private readonly sink: SessionTreeRefreshSink,
  ) {}

  /** (Re)starts applying responses; React StrictMode disposes and re-activates the same instance. */
  activate(): void {
    this.disposed = false;
  }

  /** Stops applying any response, including ones already in flight. */
  dispose(): void {
    this.disposed = true;
    this.generation++;
    this.forestGeneration++;
  }

  /** Asks an embedded board to also load the whole forest in the background from now on. */
  wantForest(includeDormant = false): Promise<RefreshResult> | null {
    if (!this.target || this.forestRequested) return null;
    this.forestRequested = true;
    return this.refresh(true, includeDormant);
  }

  refresh(silent = false, includeDormant = false): Promise<RefreshResult> {
    if (this.disposed) return Promise.resolve(null);
    if (silent && this.inflight) {
      if (!this.queued) {
        const after = this.inflight;
        this.queued = after
          .catch(() => null)
          .then(() => {
            this.queued = null;
            return this.refresh(true, includeDormant);
          });
      }
      return this.queued;
    }
    const gen = ++this.generation;
    const run = this.run(gen, silent, includeDormant);
    this.inflight = run;
    void run.finally(() => {
      if (this.inflight === run) this.inflight = null;
    });
    return run;
  }

  private current(gen: number): boolean {
    return !this.disposed && gen === this.generation;
  }

  private loadPools(): void {
    const listPools = this.adapter.listPools?.bind(this.adapter);
    if (!listPools || this.poolsInflight) return;
    this.poolsInflight = true;
    listPools()
      .then(
        (pools) => {
          if (!this.disposed) this.sink.applyPools(pools);
        },
        () => {
          // Pools only fill the spawn form's picker; keep the previous list.
        },
      )
      .finally(() => {
        this.poolsInflight = false;
      });
  }

  private fetchForest(includeDormant: boolean) {
    if (this.adapter.listProjectedTrees) {
      return this.adapter.listProjectedTrees(
        includeDormant
          ? { scope: "all", include_dormant: true, limit: 500 }
          : { scope: "live", include_dormant: false, limit: 200 },
      );
    }
    return this.adapter.listTrees().then((trees) => ({ trees, counts: undefined }));
  }

  private loadForestInBackground(includeDormant: boolean): void {
    // One background forest load at a time; a wider (dormant) request supersedes a live-only one.
    if (this.forestInflight && (this.forestInflight.includeDormant || !includeDormant)) return;
    const gen = ++this.forestGeneration;
    const marker = { includeDormant };
    this.forestInflight = marker;
    this.fetchForest(includeDormant)
      .then(
        (resp) => {
          if (!this.disposed && gen === this.forestGeneration) {
            this.sink.applyForest(resp.trees, resp.counts, includeDormant);
          }
        },
        () => {
          // The embedded board never depends on the forest; keep whatever we had.
        },
      )
      .finally(() => {
        if (this.forestInflight === marker) this.forestInflight = null;
      });
  }

  private async run(gen: number, silent: boolean, includeDormant: boolean): Promise<RefreshResult> {
    if (!silent) {
      this.sink.setLoading(true);
      this.sink.setError(null);
    }
    this.loadPools();
    try {
      if (this.target) return await this.runEmbedded(gen, silent, includeDormant, this.target);
      return await this.runForest(gen, silent, includeDormant);
    } finally {
      if (!silent && this.current(gen)) this.sink.setLoading(false);
    }
  }

  private async runForest(gen: number, silent: boolean, includeDormant: boolean): Promise<RefreshResult> {
    try {
      const resp = await this.fetchForest(includeDormant);
      if (!this.current(gen)) return null;
      this.sink.applyForest(resp.trees, resp.counts, includeDormant);
      this.sink.setError(null);
      return resp.trees;
    } catch (err) {
      if (this.current(gen) && !silent) this.sink.setError(errorMessage(err));
      return null;
    }
  }

  private async runEmbedded(
    gen: number,
    silent: boolean,
    includeDormant: boolean,
    target: SessionTreeRefreshTarget,
  ): Promise<RefreshResult> {
    if (this.forestRequested) this.loadForestInBackground(includeDormant);
    try {
      const view = await this.adapter.getTree(target.mid, target.sid, { includeDormant });
      if (!this.current(gen)) return null;
      this.lastDirect = view;
      this.sink.applyDirect(view);
      this.sink.setError(null);
    } catch (err) {
      if (!this.current(gen)) return null;
      // Keep the last good subtree; only a first load with nothing to show reports the failure.
      if (!this.lastDirect && !silent) this.sink.setError(errorMessage(err));
    }
    return null;
  }
}
