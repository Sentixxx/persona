import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { errorText, isAbort } from "../../../lib/api";
import { memoryEntries, type MemoryEntry, type MemoryFile } from "../../../lib/memory";
import { refreshAssistant } from "../../../lib/store";
import { Button, cx, Loading, toast } from "../../../ui/atoms";
import { textareaClass } from "../../assistant/parts";
import { aboutMeSaves } from "../about-me-saves";
import { MemoryDialog, MemoryRow } from "../AssistantMemory";
import { Group, Row, RowFailed, Switch } from "../SettingsParts";
import { SkillsGroup } from "../Skills";
import { STANDING_MEMORY_BYTES, type AssistantState, type ScopedApi } from "./types";

export interface MemoryPageProps {
  manager: string;
  owner: string;
  info: AssistantState | null;
  scopedApi: ScopedApi;
  setInfo: React.Dispatch<React.SetStateAction<AssistantState | null>>;
}

export function MemoryPage({ manager, owner, info, scopedApi, setInfo }: MemoryPageProps) {
  const [notesSaves] = useState(() => aboutMeSaves(manager, owner));
  const [files, setFiles] = useState<MemoryFile[] | null>(null);
  const [memoryError, setMemoryError] = useState("");
  const [open, setOpen] = useState<MemoryEntry | null>(null);
  const [dreamingBusy, setDreamingBusy] = useState(false);
  const [standingBusy, setStandingBusy] = useState(false);
  const mountedRef = useRef(true);
  const memoryAbort = useRef<AbortController | null>(null);
  const dreamingBusyRef = useRef(false);
  const standingBusyRef = useRef(false);

  const loadMemory = useCallback(async () => {
    if (!mountedRef.current) return;
    memoryAbort.current?.abort();
    const controller = new AbortController();
    memoryAbort.current = controller;
    setMemoryError("");
    try {
      const r = await scopedApi<{ files: MemoryFile[] }>("/assistant/memory?view=cards", { signal: controller.signal });
      if (controller.signal.aborted) return;
      setFiles(r.files ?? []);
    } catch (e) {
      if (controller.signal.aborted || isAbort(e)) return;
      setMemoryError(errorText(e));
      setFiles((f) => f ?? []);
    }
  }, [scopedApi]);

  useEffect(() => {
    mountedRef.current = true;
    void loadMemory();
    return () => {
      mountedRef.current = false;
      memoryAbort.current?.abort();
    };
  }, [loadMemory]);

  const setMemoryDreaming = async (on: boolean) => {
    if (dreamingBusyRef.current || !mountedRef.current || info?.manager !== manager) return;
    dreamingBusyRef.current = true;
    const before = info?.memory_dreaming;
    setDreamingBusy(true);
    setInfo((i) => (i ? { ...i, memory_dreaming: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { memory_dreaming: on } });
      if (!mountedRef.current) return;
      if (r.manager !== manager || r.memory_dreaming !== on) throw new Error(t("settings-assistantsettings.memory_dreaming_unconfirmed"));
      setInfo((i) => (i ? { ...i, memory_dreaming: r.memory_dreaming } : i));
    } catch (e) {
      if (!mountedRef.current) return;
      setInfo((i) => (i && typeof before === "boolean" ? { ...i, memory_dreaming: before } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      dreamingBusyRef.current = false;
      if (mountedRef.current) setDreamingBusy(false);
    }
  };

  const setStandingBytes = async (bytes: number) => {
    if (standingBusyRef.current || !mountedRef.current || info?.manager !== manager) return;
    standingBusyRef.current = true;
    setStandingBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { memory_extension_standing_bytes: bytes } });
      if (!mountedRef.current) return;
      if (r.manager !== manager || r.memory_extension_standing_bytes !== bytes) throw new Error(t("settings-assistantsettings.standing_memory_unconfirmed"));
      setInfo((i) => (i ? { ...i, memory_extension_standing_bytes: r.memory_extension_standing_bytes } : i));
    } catch (e) {
      if (!mountedRef.current) return;
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      standingBusyRef.current = false;
      if (mountedRef.current) setStandingBusy(false);
    }
  };

  const entries = useMemo(() => memoryEntries(files ?? []), [files]);
  const openEntry = open && (entries.find((entry) => entry.file.name === open.file.name) ?? open);

  return (
    <>
      <Group anchor="knows" title={t("settings-assistantsettings.knows_title")} footer={t("settings-assistantsettings.knows_footer")}>
        {info && (
          <AboutMe
            notesSaves={notesSaves}
            info={info}
            onSaved={(notes) => setInfo((i) => (i ? { ...i, notes, notes_effective: notes.trim() } : i))}
          />
        )}
        <div className="flex items-center gap-2 px-4 pt-3 pb-1.5">
          <span className="flex-1 text-[13px] font-medium text-ink">{t("settings-assistantsettings.memory")}</span>
          {files && entries.length > 0 && (
            <span className="text-[11.5px] text-ink-3 tabular-nums">
              {t("settings-assistantsettings.memory_count", { count: entries.length })}
            </span>
          )}
        </div>
        {memoryError && (
          <RowFailed text={t("settings-assistantsettings.memory_load_failed", { error: memoryError })} retry={t("settings-assistantsettings.retry")} onRetry={() => void loadMemory()} />
        )}
        {files === null ? (
          <div className="px-4 py-4"><Loading /></div>
        ) : entries.length === 0 && !memoryError ? (
          <p className="px-4 py-4 text-[12.5px] leading-relaxed text-ink-3">
            {t("settings-assistantsettings.memory_empty")}
          </p>
        ) : (
          entries.map((e) => <MemoryRow key={e.file.name} e={e} onOpen={() => setOpen(e)} />)
        )}
      </Group>

      {typeof info?.memory_dreaming === "boolean" && (
        <Group anchor="memory-dreaming" footer={t("settings-assistantsettings.memory_dreaming_footer")}>
          <Row label={t("settings-assistantsettings.memory_dreaming")} hint={t("settings-assistantsettings.memory_dreaming_hint")} wrapHint>
            <Switch
              on={info.memory_dreaming}
              onChange={(v) => void setMemoryDreaming(v)}
              disabled={dreamingBusy || info.manager !== manager}
              label={t("settings-assistantsettings.memory_dreaming")}
            />
          </Row>
        </Group>
      )}

      {typeof info?.memory_extension_standing_bytes === "number" && (
        <Group anchor="standing-memory" footer={t("settings-assistantsettings.standing_memory_footer")}>
          <Row label={t("settings-assistantsettings.standing_memory")} hint={t("settings-assistantsettings.standing_memory_hint")} wrapHint>
            <select
              aria-label={t("settings-assistantsettings.standing_memory")}
              value={String(info.memory_extension_standing_bytes)}
              disabled={info.manager !== manager || standingBusy}
              className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field"
              onChange={(e) => void setStandingBytes(Number(e.target.value))}
            >
              {!(STANDING_MEMORY_BYTES as readonly number[]).includes(info.memory_extension_standing_bytes) && (
                <option value={String(info.memory_extension_standing_bytes)} disabled>{info.memory_extension_standing_bytes}</option>
              )}
              {STANDING_MEMORY_BYTES.map((bytes) => (
                <option key={bytes} value={String(bytes)}>{t(`settings-assistantsettings.standing_memory_${bytes / 1024}kb`)}</option>
              ))}
            </select>
          </Row>
        </Group>
      )}

      <SkillsGroup manager={manager} machineId={info?.machine_id} />

      {openEntry && (
        <MemoryDialog
          scopedApi={scopedApi}
          key={openEntry.file.name}
          entry={openEntry}
          onClose={() => setOpen(null)}
          onChanged={() => void loadMemory()}
        />
      )}
    </>
  );
}

function AboutMe({ notesSaves, info, onSaved }: { notesSaves: ReturnType<typeof aboutMeSaves>; info: AssistantState; onSaved: (notes: string) => void }) {
  const original = info.notes ?? info.notes_effective ?? "";
  const [text, setText] = useState(() => notesSaves.pending?.value ?? notesSaves.saved ?? original);
  const [base, setBase] = useState(() => notesSaves.saved ?? original);
  const [busy, setBusy] = useState(false);
  const changed = text !== base;
  const latest = useRef({ text, changed });
  latest.current = { text, changed };
  const editor = useRef({ generation: 0, mounted: false });

  const acknowledge = async (value: string, promise: Promise<boolean>, quiet: boolean, notify = true) => {
    const generation = editor.current.generation;
    if (editor.current.mounted) setBusy(true);
    const current = () => notesSaves.current(generation) && (quiet || editor.current.mounted);
    try {
      if (!await promise || !current()) return;
      if (editor.current.mounted) {
        setBase(value);
        onSaved(value);
        void refreshAssistant().catch(() => {});
      }
      if (notify) toast(t(quiet ? "settings-assistantsettings.about_saved" : "settings-assistantsettings.saved_new_chats"), "ok");
    } catch (e) {
      if (current() && (notify || latest.current.text === value)) toast(t("settings-assistantsettings.about_save_failed", { error: errorText(e) }), "error");
    } finally {
      if (current() && editor.current.mounted) setBusy(false);
    }
  };
  const save = (value = text, quiet = false) => acknowledge(value, notesSaves.save(value), quiet);

  useEffect(() => {
    editor.current = { generation: notesSaves.attach(), mounted: true };
    const pending = notesSaves.pending;
    if (pending) void acknowledge(pending.value, pending.promise, true, false);
    else if (notesSaves.saved !== undefined) { setBase(notesSaves.saved); onSaved(notesSaves.saved); }
    return () => {
      editor.current.mounted = false;
      const { text: value, changed: dirty } = latest.current;
      if (dirty || (notesSaves.pending && notesSaves.pending.value !== value)) void save(value, true);
      notesSaves.detach();
    };
  }, [notesSaves]);

  return (
    <div className="px-4 py-3">
      <div className="mb-2 flex items-center gap-2">
        <span className="flex-1 text-[13px] font-medium text-ink">{t("settings-assistantsettings.about_me")}</span>
        {info.notes === undefined && original && <span className="text-[11px] text-ink-3">{t("settings-assistantsettings.from_hub")}</span>}
      </div>
      <textarea
        className={cx(textareaClass, "min-h-[132px]")}
        rows={6}
        value={text}
        aria-label={t("settings-assistantsettings.about_me")}
        placeholder={t("settings-assistantsettings.about_placeholder")}
        onChange={(e) => setText(e.target.value)}
      />
      <div className="mt-2 flex items-start gap-3">
        <p className="min-w-0 flex-1 text-[11.5px] leading-relaxed text-ink-3">
          {t("settings-assistantsettings.about_note")}
          {info.notes === undefined && original ? t("settings-assistantsettings.about_note_hub") : ""}
        </p>
        {changed && <Button tone="quiet" disabled={busy} onClick={() => setText(base)}>{t("settings-assistantsettings.revert")}</Button>}
        <Button tone="primary" busy={busy} disabled={!changed} onClick={() => void save()}>{t("common.save")}</Button>
      </div>
    </div>
  );
}
