import { Suspense, useCallback, useEffect, useState } from "react";
import { t } from "../../../i18n";
import { errorText } from "../../../lib/api";
import { lazyPage } from "../../../lib/lazy-page";
import { permissionModes } from "../../../lib/session-actions";
import { Button, cx, Loading, toast } from "../../../ui/atoms";
import { textareaClass } from "../../assistant/parts";
import { PageBoundary } from "../../PageBoundary";
import { Group, Row, Switch } from "../SettingsParts";
import type { AssistantState, ScopedApi } from "./types";

const StandingAuthorizations = lazyPage(() => import("../StandingAuthorizations").then((m) => m.StandingAuthorizations));
const OutboundMessages = lazyPage(() => import("../OutboundMessages").then((m) => m.OutboundMessages));

export interface SecurityPageProps {
  manager: string;
  info: AssistantState | null;
  scopedApi: ScopedApi;
  setInfo: React.Dispatch<React.SetStateAction<AssistantState | null>>;
}

export function SecurityPage({ manager, info, scopedApi, setInfo }: SecurityPageProps) {
  const [outboundRevision, setOutboundRevision] = useState(0);
  const outboundChanged = useCallback(() => setOutboundRevision((n) => n + 1), []);
  const [permissionBusy, setPermissionBusy] = useState(false);
  const [readonlyBusy, setReadonlyBusy] = useState(false);
  const [mirrorBusy, setMirrorBusy] = useState(false);
  const [previewBusy, setPreviewBusy] = useState(false);
  const [ownerApprovalBusy, setOwnerApprovalBusy] = useState(false);

  const setPermission = async (mode: string) => {
    setPermissionBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { default_permission_mode: mode } });
      if (r.manager !== manager || r.default_permission_mode !== mode) throw new Error(t("settings-assistantsettings.default_permissions_unconfirmed"));
      setInfo((i) => (i ? { ...i, default_permission_mode: r.default_permission_mode } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setPermissionBusy(false);
    }
  };

  const setReadonlyMode = async (mode: "sandbox" | "prompt") => {
    setReadonlyBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { readonly_mode: mode } });
      if (r.manager !== manager || r.readonly_mode !== mode) throw new Error(t("settings-assistantsettings.readonly_mode_unconfirmed"));
      setInfo((i) => (i ? { ...i, readonly_mode: r.readonly_mode } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setReadonlyBusy(false);
    }
  };

  const setApprovalMirror = async (on: boolean) => {
    setMirrorBusy(true);
    setInfo((i) => (i ? { ...i, approval_mirror_main: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { approval_mirror_main: on } });
      setInfo((i) => (i ? { ...i, approval_mirror_main: r.approval_mirror_main ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, approval_mirror_main: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setMirrorBusy(false);
    }
  };

  const savePreview = async (change: { approval_inline_preview: boolean } | { approval_inline_preview_max_chars: number }) => {
    setPreviewBusy(true);
    try {
      const response = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: change });
      if (response.manager !== manager || ("approval_inline_preview" in change
        ? response.approval_inline_preview !== change.approval_inline_preview
        : response.approval_inline_preview_max_chars !== change.approval_inline_preview_max_chars)) {
        throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      }
      setInfo((current) => current?.manager === manager ? { ...current, ...change } : current);
    } catch (error) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(error) }), "error");
    } finally {
      setPreviewBusy(false);
    }
  };

  const setOwnerApproval = async (field: "owner_reply_approval" | "persistent_owner_action_cards", on: boolean) => {
    const before = info;
    setOwnerApprovalBusy(true);
    setInfo((i) => (i ? { ...i, [field]: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { [field]: on } });
      if (r.manager !== manager || r[field] !== on) throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      setInfo((i) => (i ? { ...i, [field]: r[field] } : i));
    } catch (e) {
      setInfo((i) => (i && before ? { ...i, [field]: before[field] } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setOwnerApprovalBusy(false);
    }
  };

  const setOwnerApprovalPhrases = async (phrases: string[]) => {
    setOwnerApprovalBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { owner_reply_approval_phrases: phrases } });
      if (r.manager !== manager || JSON.stringify(r.owner_reply_approval_phrases) !== JSON.stringify(phrases)) {
        throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      }
      setInfo((i) => (i ? { ...i, owner_reply_approval_phrases: r.owner_reply_approval_phrases } : i));
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      throw e;
    } finally {
      setOwnerApprovalBusy(false);
    }
  };

  return (
    <>
      <Group title={t("settings-assistantsettings.default_permissions")} footer={t("settings-assistantsettings.default_permissions_hint")}>
        <Row label={t("settings-assistantsettings.default_permissions")} anchor="default-permissions">
          <select
            aria-label={t("settings-assistantsettings.default_permissions")}
            value={info?.default_permission_mode ?? ""}
            disabled={!info || info.manager !== manager || permissionBusy}
            className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-[13px] text-ink shadow-inset-field"
            onChange={(e) => void setPermission(e.target.value)}
          >
            <option value="" disabled>{t("settings-assistantsettings.default_permissions_unset")}</option>
            {permissionModes().map((mode) => <option key={mode.id} value={mode.id}>{mode.title}</option>)}
          </select>
        </Row>
        <Row label={t("settings-assistantsettings.readonly_mode")} hint={t("settings-assistantsettings.readonly_mode_hint")} wrapHint stackOnNarrow anchor="readonly-mode">
          <select
            aria-label={t("settings-assistantsettings.readonly_mode")}
            value={info?.readonly_mode ?? "sandbox"}
            disabled={!info || info.manager !== manager || readonlyBusy}
            className="min-w-0 max-w-full rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field pointer-coarse:min-h-11"
            onChange={(e) => void setReadonlyMode(e.target.value as "sandbox" | "prompt")}
          >
            <option value="sandbox">{t("settings-assistantsettings.readonly_mode_sandbox")}</option>
            <option value="prompt">{t("settings-assistantsettings.readonly_mode_prompt")}</option>
          </select>
        </Row>
        {typeof info?.approval_mirror_main === "boolean" && (
          <Row label={t("settings-assistantsettings.approval_mirror_main")} hint={t("settings-assistantsettings.approval_mirror_main_hint")} wrapHint stackOnNarrow anchor="approval-mirror-main">
            <Switch on={info.approval_mirror_main} onChange={(v) => void setApprovalMirror(v)} disabled={mirrorBusy || info.manager !== manager} label={t("settings-assistantsettings.approval_mirror_main")} />
          </Row>
        )}
        {typeof info?.approval_inline_preview === "boolean" && (
          <Row label={t("settings-assistantsettings.approval_inline_preview")} hint={t("settings-assistantsettings.approval_inline_preview_hint")} wrapHint stackOnNarrow anchor="approval-inline-preview">
            <Switch on={info.approval_inline_preview} onChange={(on) => void savePreview({ approval_inline_preview: on })}
              disabled={previewBusy || info.manager !== manager} label={t("settings-assistantsettings.approval_inline_preview")} />
          </Row>
        )}
        {info?.approval_inline_preview && typeof info.approval_inline_preview_max_chars === "number" && (
          <Row label={t("settings-assistantsettings.approval_inline_preview_max_chars")} hint={t("settings-assistantsettings.approval_inline_preview_max_chars_hint")} wrapHint stackOnNarrow>
            <input key={`${manager}:${info.approval_inline_preview_max_chars}:${previewBusy}`}
              type="number" min={200} max={8000} step={1} required defaultValue={info.approval_inline_preview_max_chars}
              aria-label={t("settings-assistantsettings.approval_inline_preview_max_chars")}
              className="w-24 rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field"
              disabled={previewBusy || info.manager !== manager}
              onKeyDown={(event) => {
                if (event.key === "Enter") event.currentTarget.blur();
                if (event.key === "Escape") event.currentTarget.value = String(info.approval_inline_preview_max_chars);
              }}
              onBlur={({ currentTarget }) => {
                if (!currentTarget.validity.valid) {
                  currentTarget.value = String(info.approval_inline_preview_max_chars);
                  toast(t("settings-assistantsettings.approval_inline_preview_max_chars_invalid"), "error");
                } else if (currentTarget.valueAsNumber !== info.approval_inline_preview_max_chars) {
                  void savePreview({ approval_inline_preview_max_chars: currentTarget.valueAsNumber });
                }
              }} />
          </Row>
        )}
      </Group>

      <PageBoundary page="outbound-messages">
        <Suspense fallback={<Loading />}>
          <OutboundMessages manager={manager} changed={outboundChanged} />
        </Suspense>
      </PageBoundary>

      <PageBoundary page="standing-authorizations">
        <Suspense fallback={<Group anchor="standing-authorizations" title={t("settings-standing.title")}><Loading /></Group>}>
          <StandingAuthorizations key={outboundRevision} manager={manager} />
        </Suspense>
      </PageBoundary>

      {typeof info?.owner_reply_approval === "boolean" && typeof info.persistent_owner_action_cards === "boolean" && Array.isArray(info.owner_reply_approval_phrases) && (
        <Group anchor="owner-reply-approval" title={t("settings-assistantsettings.owner_approval_title")} footer={t("settings-assistantsettings.owner_approval_footer")}>
          <Row label={t("settings-assistantsettings.owner_approval_switch")} hint={t("settings-assistantsettings.owner_approval_switch_hint")} wrapHint>
            <Switch on={info.owner_reply_approval} onChange={(v) => void setOwnerApproval("owner_reply_approval", v)} disabled={ownerApprovalBusy} label={t("settings-assistantsettings.owner_approval_switch")} />
          </Row>
          <Row label={t("settings-assistantsettings.owner_approval_persistent")} hint={t("settings-assistantsettings.owner_approval_persistent_hint")} wrapHint>
            <Switch on={info.persistent_owner_action_cards} onChange={(v) => void setOwnerApproval("persistent_owner_action_cards", v)} disabled={ownerApprovalBusy} label={t("settings-assistantsettings.owner_approval_persistent")} />
          </Row>
          <OwnerApprovalPhrasesField value={info.owner_reply_approval_phrases} disabled={ownerApprovalBusy} muted={!info.owner_reply_approval} onSave={setOwnerApprovalPhrases} />
        </Group>
      )}
    </>
  );
}

function OwnerApprovalPhrasesField({ value, disabled, muted, onSave }: { value: string[]; disabled: boolean; muted: boolean; onSave: (phrases: string[]) => Promise<void> }) {
  const [draft, setDraft] = useState(value.join("\n"));
  const [saving, setSaving] = useState(false);
  useEffect(() => { if (!saving) setDraft(value.join("\n")); }, [value, saving]);
  const phrases = draft.split("\n").map((phrase) => phrase.trim()).filter(Boolean);
  const changed = JSON.stringify(phrases) !== JSON.stringify(value);
  const save = async () => {
    setSaving(true);
    try { await onSave(phrases); } catch { /* handled by parent */ } finally { setSaving(false); }
  };
  return (
    <div className="px-4 py-3">
      <label className={cx("mb-2 block text-meta font-medium", muted ? "text-ink-2" : "text-ink")} htmlFor="owner-approval-phrases">{t("settings-assistantsettings.owner_approval_phrases")}</label>
      <textarea
        id="owner-approval-phrases"
        aria-describedby="owner-approval-phrases-hint"
        aria-label={t("settings-assistantsettings.owner_approval_phrases")}
        className={cx(textareaClass, "min-h-24 font-mono")}
        value={draft}
        disabled={disabled || saving}
        onChange={(e) => setDraft(e.target.value)}
      />
      <div className="mt-2 flex items-center gap-3">
        <p id="owner-approval-phrases-hint" className="min-w-0 flex-1 text-label leading-relaxed text-ink-3">
          {muted && <span className="block text-ink-2">{t("settings-assistantsettings.owner_approval_phrases_inactive_hint")}</span>}
          {t("settings-assistantsettings.owner_approval_phrases_hint")}
        </p>
        <Button disabled={disabled || saving || !changed || phrases.length === 0} onClick={() => void save()}>{t("settings-assistantsettings.owner_approval_save_phrases")}</Button>
      </div>
    </div>
  );
}
