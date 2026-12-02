// Lazy-loaded batch cleanup dialog for quickly archiving stale/offline Agent sessions.
import { useEffect, useMemo, useState } from "react";
import { api } from "../../lib/api";
import {
  appArchiveDeps,
  archiveAgentsBatch,
  selectStaleArchivableSessions,
  type StaleArchivePreset,
} from "../../lib/agent-archives";
import { ago, sessionTitle } from "../../lib/format";
import { navigate } from "../../lib/router";
import { useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { Button, cx, Dialog, Spinner, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";

const PRESETS: Array<{ id: StaleArchivePreset; label: string; hint: string }> = [
  { id: "7d", label: "7 天前未活跃", hint: "超过 7 天无新动态的非运行中会话" },
  { id: "3d", label: "3 天前未活跃", hint: "超过 3 天无新动态的非运行中会话" },
  { id: "1d", label: "24 小时前未活跃", hint: "超过 24 小时无新动态的非运行中会话" },
  { id: "offline", label: "全部已离线", hint: "所有已停止/离线的历史会话" },
];

export interface QuickArchiveDialogProps {
  open: boolean;
  onClose: () => void;
  onAfterArchive?: () => void;
}

export function QuickArchiveDialog({ open, onClose, onAfterArchive }: QuickArchiveDialogProps) {
  const features = useStore((s) => s.features);
  const storeSessions = useStore((s) => s.sessions);
  const storeSummaries = useStore((s) => s.sessionSummaries);
  const pins = useStore((s) => s.pins);

  const [remoteSessions, setRemoteSessions] = useState<Session[] | null>(null);
  const [loading, setLoading] = useState(false);
  const [preset, setPreset] = useState<StaleArchivePreset>("7d");
  const [skipPinned, setSkipPinned] = useState(true);
  const [running, setRunning] = useState(false);
  const [progress, setProgress] = useState<{ done: number; total: number } | null>(null);

  useEffect(() => {
    if (!open) return;
    let alive = true;
    setLoading(true);
    void api<{ sessions?: Session[] } | Session[]>("/sessions")
      .then((res) => {
        if (!alive) return;
        const rows = Array.isArray(res) ? res : res?.sessions ?? [];
        setRemoteSessions(rows);
      })
      .catch(() => {
        if (alive) setRemoteSessions(null);
      })
      .finally(() => {
        if (alive) setLoading(false);
      });
    return () => {
      alive = false;
    };
  }, [open]);

  const allSessions = useMemo(() => {
    const merged: Session[] = [];
    if (remoteSessions) merged.push(...remoteSessions);
    for (const list of Object.values(storeSessions)) merged.push(...list);
    merged.push(...storeSummaries);
    return merged;
  }, [remoteSessions, storeSessions, storeSummaries]);

  const pinnedKeys = useMemo(() => new Set(pins.sessions), [pins.sessions]);

  const counts = useMemo(() => {
    const map: Record<StaleArchivePreset, number> = { "7d": 0, "3d": 0, "1d": 0, offline: 0 };
    for (const p of PRESETS) {
      map[p.id] = selectStaleArchivableSessions(allSessions, {
        features,
        preset: p.id,
        pinnedKeys,
        skipPinned,
      }).length;
    }
    return map;
  }, [allSessions, features, pinnedKeys, skipPinned]);

  const targets = useMemo(
    () =>
      selectStaleArchivableSessions(allSessions, {
        features,
        preset,
        pinnedKeys,
        skipPinned,
      }),
    [allSessions, features, preset, pinnedKeys, skipPinned],
  );

  const runArchive = async () => {
    if (running || targets.length === 0) return;
    setRunning(true);
    setProgress({ done: 0, total: targets.length });
    try {
      const res = await archiveAgentsBatch(targets, appArchiveDeps, (done, total) => {
        setProgress({ done, total });
      });
      if (res.archived > 0) {
        toast(
          res.failed > 0
            ? `已归档 ${res.archived} 个旧会话（${res.failed} 个失败）`
            : `已归档 ${res.archived} 个旧会话`,
          res.failed > 0 ? "info" : "ok",
          {
            label: "查看已归档",
            run: () => navigate({ name: "agent-archives" }),
          },
        );
      } else if (res.failed > 0) {
        toast(`归档失败（${res.failed} 个会话未能归档）`, "error");
      }
      onAfterArchive?.();
      onClose();
    } finally {
      setRunning(false);
      setProgress(null);
    }
  };

  const pct = progress && progress.total > 0 ? Math.round((progress.done / progress.total) * 100) : 0;

  return (
    <Dialog
      open={open}
      title="快速清理旧会话"
      onClose={() => { if (!running) onClose(); }}
      footer={
        <>
          <Button tone="quiet" disabled={running} onClick={onClose}>
            取消
          </Button>
          <Button
            tone="primary"
            busy={running}
            disabled={loading || targets.length === 0}
            testId="quick-archive-confirm"
            onClick={() => void runArchive()}
          >
            {running && progress
              ? `正在归档 ${progress.done}/${progress.total}…`
              : targets.length > 0
                ? `归档这 ${targets.length} 个会话`
                : "没有可归档会话"}
          </Button>
        </>
      }
    >
      <div className="space-y-3.5 text-[13px] text-ink-2">
        <div className="grid grid-cols-2 gap-2">
          {PRESETS.map((p) => {
            const active = preset === p.id;
            const n = counts[p.id];
            return (
              <button
                key={p.id}
                type="button"
                disabled={running}
                data-testid={`quick-archive-preset-${p.id}`}
                onClick={() => setPreset(p.id)}
                className={cx(
                  "flex flex-col items-start rounded-control border px-3 py-2 text-left transition-colors",
                  active
                    ? "border-ink/40 bg-field text-ink"
                    : "border-hairline bg-surface hover:bg-hover",
                )}
              >
                <div className="flex w-full items-center justify-between gap-2">
                  <span className="font-medium text-ink">{p.label}</span>
                  <span className="rounded-full bg-inset px-1.5 py-0.5 text-[11px] font-medium tabular-nums text-ink-2">
                    {loading && remoteSessions === null ? "…" : n}
                  </span>
                </div>
                <span className="mt-0.5 text-[11px] text-ink-3">{p.hint}</span>
              </button>
            );
          })}
        </div>

        <label className="flex cursor-pointer items-center gap-2 text-[12px] text-ink-2 select-none">
          <input
            type="checkbox"
            checked={skipPinned}
            disabled={running}
            onChange={(e) => setSkipPinned(e.target.checked)}
            className="size-3.5 rounded border-line accent-ink"
          />
          <span>跳过已置顶会话（运行中 / 等待审批的会话也会自动跳过）</span>
        </label>

        {loading && remoteSessions === null ? (
          <div className="flex items-center gap-2 rounded-control bg-field/60 px-3 py-2.5 text-[12px] text-ink-3">
            <Spinner size={13} />
            <span>正在统计可归档会话…</span>
          </div>
        ) : targets.length > 0 ? (
          <div className="rounded-control border border-hairline bg-inset/40 px-3 py-2">
            <div className="mb-1.5 flex items-center justify-between text-[11.5px] text-ink-3">
              <span>即将归档（最旧优先预览）</span>
              <span className="tabular-nums">共 {targets.length} 个</span>
            </div>
            <ul className="space-y-1 text-[12px]">
              {targets.slice(0, 5).map((s) => (
                <li key={`${s.machine_id}/${s.session_id}`} className="flex items-center justify-between gap-2">
                  <span className="flex min-w-0 items-center gap-1.5 truncate text-ink">
                    <Icon name="archive" size={11} className="shrink-0 text-ink-3" />
                    <span className="truncate">{sessionTitle(s)}</span>
                  </span>
                  <span className="shrink-0 text-[11px] tabular-nums text-ink-3">
                    {s.updated_at ? ago(s.updated_at) : s.status || "离线"}
                  </span>
                </li>
              ))}
            </ul>
            {targets.length > 5 && (
              <p className="mt-1.5 text-[11px] text-ink-3">还有 {targets.length - 5} 个会话…</p>
            )}
          </div>
        ) : (
          <div className="rounded-control bg-field/60 px-3 py-2.5 text-[12px] text-ink-3">
            当前筛选条件下没有需要归档的旧会话。
          </div>
        )}

        {running && progress && (
          <div className="space-y-1">
            <div className="h-1.5 w-full overflow-hidden rounded-full bg-field">
              <div className="h-full rounded-full bg-ink transition-[width] duration-150" style={{ width: `${pct}%` }} />
            </div>
          </div>
        )}

        <p className="text-[11.5px] leading-relaxed text-ink-3">
          归档只会把会话移出活跃列表，不会删除本地聊天记录；随时可在「已归档的 Agent」里一键恢复，收到新消息也会自动回到列表。
        </p>
      </div>
    </Dialog>
  );
}
