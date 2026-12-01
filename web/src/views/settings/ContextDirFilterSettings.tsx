// Settings › Assistant › Context folders (whitelist-first path filter for Assistant live context and wakeups).
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, errorText } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { composing } from "../../lib/send-history";
import { useStore } from "../../lib/store";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { Group, Pill, Row, settingsInputClass, Switch } from "./SettingsParts";

export type ContextDirFilterMode = "" | "whitelist" | "all";
export type ContextDirRuleAction = "include" | "exclude";

export interface ContextDirRule {
  machine_id: string;
  pattern: string;
  action: ContextDirRuleAction;
  enabled: boolean;
}

export interface ContextDirFilterState {
  configured: boolean;
  mode: ContextDirFilterMode;
  rules: ContextDirRule[];
  can_write?: boolean;
}

export function cleanContextDirPattern(raw: string): string {
  return raw.trim().replace(/\/+$/, "");
}

export function validateContextDirPattern(raw: string, machineId: string, existing: ContextDirRule[]): string {
  const p = cleanContextDirPattern(raw);
  if (!p) return "";
  if (!p.startsWith("/") && !p.startsWith("~/") && !p.startsWith("*")) {
    return t("settings-contextfilter.err_pattern");
  }
  if (p === "/" || p === "~" || p === "*" || p === "**" || p === "/*") {
    return t("settings-contextfilter.err_pattern");
  }
  const targetMachine = machineId.trim() || "*";
  if (existing.some((r) => (r.machine_id || "*") === targetMachine && cleanContextDirPattern(r.pattern) === p)) {
    return t("settings-contextfilter.err_duplicate");
  }
  return "";
}

export function ContextDirFilterSettings({ manager }: { manager?: string }) {
  const machines = useStore((s) => s.machines);
  const [state, setState] = useState<ContextDirFilterState | null>(null);
  const [error, setError] = useState("");
  const [unsupported, setUnsupported] = useState(false);
  const [reload, setReload] = useState(0);
  const [busy, setBusy] = useState(false);

  // Whitelist-first defaults for the add-rule form.
  const [machineId, setMachineId] = useState("*");
  const [action, setAction] = useState<ContextDirRuleAction>("include");
  const [pattern, setPattern] = useState("");

  const scopedApi = <T,>(path: string, init?: Parameters<typeof api<T>>[1]) =>
    api<T>(path, manager ? { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager } } : init);

  useEffect(() => {
    let dead = false;
    setError("");
    setUnsupported(false);
    scopedApi<ContextDirFilterState>("/assistant/context-filter")
      .then((r) => {
        if (dead) return;
        setState({
          configured: Boolean(r.configured),
          mode: r.mode ?? "",
          rules: Array.isArray(r.rules) ? r.rules : [],
          can_write: r.can_write,
        });
      })
      .catch((e) => {
        if (dead) return;
        if (e instanceof ApiError && e.status === 404) setUnsupported(true);
        else setError(errorText(e));
      });
    return () => {
      dead = true;
    };
  }, [manager, reload]);

  const readOnly = state?.can_write === false;

  const save = async (nextMode: ContextDirFilterMode, nextRules: ContextDirRule[]) => {
    if (busy || readOnly) return false;
    const before = state;
    const payload = { mode: nextMode, rules: nextRules };
    setBusy(true);
    try {
      const saved = await scopedApi<ContextDirFilterState>("/assistant/context-filter", { method: "PUT", json: payload });
      setState({
        configured: Boolean(saved.configured),
        mode: saved.mode ?? "",
        rules: Array.isArray(saved.rules) ? saved.rules : [],
        can_write: saved.can_write,
      });
      toast(t("settings-contextfilter.saved"), "ok");
      return true;
    } catch (e) {
      setState(before);
      toast(t("settings-contextfilter.save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      setBusy(false);
    }
  };

  const handleModeChange = (nextMode: ContextDirFilterMode) => {
    if (!state) return;
    // Turning the filter off clears rules so the server accepts mode="" cleanly.
    const nextRules = nextMode === "" ? [] : state.rules;
    void save(nextMode, nextRules);
  };

  const patternErr = state ? validateContextDirPattern(pattern, machineId, state.rules) : "";

  const handleAdd = async () => {
    if (!state || readOnly || busy) return;
    const cleaned = cleanContextDirPattern(pattern);
    if (!cleaned || patternErr) return;
    // Whitelist-first: adding a rule when filter is off automatically activates whitelist mode
    // (or all mode if the user explicitly added an exclude rule first).
    const nextMode: ContextDirFilterMode =
      state.mode || (action === "include" ? "whitelist" : "all");
    const nextRules: ContextDirRule[] = [
      ...state.rules,
      {
        machine_id: machineId || "*",
        pattern: cleaned,
        action,
        enabled: true,
      },
    ];
    if (await save(nextMode, nextRules)) {
      setPattern("");
    }
  };

  const handleToggle = (index: number, enabled: boolean) => {
    if (!state) return;
    const nextRules = state.rules.map((r, i) => (i === index ? { ...r, enabled } : r));
    void save(state.mode || "whitelist", nextRules);
  };

  const handleRemove = (index: number) => {
    if (!state) return;
    const nextRules = state.rules.filter((_, i) => i !== index);
    void save(state.mode, nextRules);
  };

  const machineLabel = (id: string) => {
    if (!id || id === "*") return t("settings-contextfilter.machine_all");
    return machines.find((m) => m.id === id)?.name || id;
  };

  return (
    <Group
      anchor="context-dir-filter"
      title={t("settings-contextfilter.title")}
      footer={t("settings-contextfilter.footer")}
    >
      {!state ? (
        unsupported ? (
          <p className="px-4 py-3 text-[12.5px] text-ink-3">{t("settings-contextfilter.unsupported")}</p>
        ) : error ? (
          <div className="flex items-center gap-3 px-4 py-3">
            <p role="alert" className="min-w-0 flex-1 text-[12.5px] text-red">
              {t("settings-contextfilter.load_failed", { error })}
            </p>
            <Button tone="secondary" icon="retry" onClick={() => setReload((n) => n + 1)}>
              {t("settings-contextfilter.retry")}
            </Button>
          </div>
        ) : (
          <div className="px-4 py-3">
            <Loading />
          </div>
        )
      ) : (
        <>
          <Row
            label={t("settings-contextfilter.mode_label")}
            hint={t("settings-contextfilter.mode_hint")}
            wrapHint
            stackOnNarrow
          >
            <select
              aria-label={t("settings-contextfilter.mode_label")}
              value={state.mode}
              disabled={busy || readOnly}
              onChange={(e) => handleModeChange(e.target.value as ContextDirFilterMode)}
              className="w-full min-w-0 max-w-[240px] rounded-control bg-field px-3 py-2 text-[13px] text-ink shadow-inset-field sm:w-auto [@media(pointer:coarse)]:min-h-11"
            >
              <option value="whitelist">{t("settings-contextfilter.mode_whitelist")}</option>
              <option value="all">{t("settings-contextfilter.mode_all")}</option>
              <option value="">{t("settings-contextfilter.mode_off")}</option>
            </select>
          </Row>

          {state.rules.length === 0 ? (
            <p className="px-4 py-3 text-[12px] text-ink-3">
              {state.mode === "whitelist"
                ? t("settings-contextfilter.empty_whitelist")
                : state.mode === "all"
                  ? t("settings-contextfilter.empty_all")
                  : t("settings-contextfilter.empty_off")}
            </p>
          ) : (
            state.rules.map((rule, idx) => (
              <div
                key={`${rule.machine_id}:${rule.pattern}`}
                className="flex flex-wrap items-center gap-2 px-4 py-2.5"
              >
                <Pill tone={rule.action === "include" ? "green" : undefined}>
                  {rule.action === "include"
                    ? t("settings-contextfilter.action_include")
                    : t("settings-contextfilter.action_exclude")}
                </Pill>
                <Pill>{machineLabel(rule.machine_id)}</Pill>
                <span
                  className={cx(
                    "min-w-0 flex-1 truncate font-mono text-[12.5px]",
                    rule.enabled ? "text-ink" : "text-ink-3 line-through",
                  )}
                  title={rule.pattern}
                >
                  {rule.pattern}
                </span>
                <Switch
                  on={rule.enabled}
                  disabled={busy || readOnly}
                  label={t("settings-contextfilter.toggle_rule", { pattern: rule.pattern })}
                  onChange={(on) => handleToggle(idx, on)}
                />
                <Button
                  size="sm"
                  tone="quiet"
                  disabled={busy || readOnly}
                  onClick={() => handleRemove(idx)}
                >
                  {t("settings-contextfilter.remove_rule")}
                </Button>
              </div>
            ))
          )}

          {!readOnly && (
            <div className="flex flex-col gap-2 px-4 py-3 sm:flex-row sm:items-start">
              <select
                aria-label={t("settings-contextfilter.action_label")}
                value={action}
                disabled={busy}
                onChange={(e) => setAction(e.target.value as ContextDirRuleAction)}
                className="h-8 rounded-control bg-field px-2.5 text-[12.5px] text-ink shadow-inset-field"
              >
                <option value="include">{t("settings-contextfilter.action_include")}</option>
                <option value="exclude">{t("settings-contextfilter.action_exclude")}</option>
              </select>
              <select
                aria-label={t("settings-contextfilter.machine_label")}
                value={machineId}
                disabled={busy}
                onChange={(e) => setMachineId(e.target.value)}
                className="h-8 rounded-control bg-field px-2.5 text-[12.5px] text-ink shadow-inset-field"
              >
                <option value="*">{t("settings-contextfilter.machine_all")}</option>
                {machines.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.name || m.id}
                  </option>
                ))}
              </select>
              <div className="min-w-0 flex-1">
                <input
                  value={pattern}
                  disabled={busy}
                  onChange={(e) => setPattern(e.target.value)}
                  onKeyDown={(e) => !composing(e.nativeEvent) && e.key === "Enter" && void handleAdd()}
                  placeholder={t("settings-contextfilter.pattern_placeholder")}
                  aria-label={t("settings-contextfilter.pattern_label")}
                  spellCheck={false}
                  autoComplete="off"
                  className={cx(settingsInputClass, "font-mono text-[12px]")}
                />
                {pattern && patternErr && (
                  <p className="mt-1 text-[11.5px] text-red">{patternErr}</p>
                )}
              </div>
              <Button
                tone="secondary"
                icon="plus"
                busy={busy}
                disabled={busy || !cleanContextDirPattern(pattern) || Boolean(patternErr)}
                onClick={() => void handleAdd()}
              >
                {t("settings-contextfilter.add_rule")}
              </Button>
            </div>
          )}
        </>
      )}
    </Group>
  );
}
