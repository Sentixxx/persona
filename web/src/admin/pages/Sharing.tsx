import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { ago } from "../../lib/format";
import { Button, Dialog, cx, toast } from "../../ui/atoms";
import {
  adminApi,
  AdminError,
  bindManagerOwner,
  createOwnerSubject,
  errorText,
  getAdminSessions,
  getOwnerSubjectsOverview,
  revokeAdminShare,
  unbindManagerOwner,
} from "../api";
import { AdminIcon, type AdminIconName } from "../icons";
import { centerName, dateTime, deviceKindLabel } from "../logic";
import { Card, Dot, EmptyState, ErrorBox, Field, Loader, Notice, PageHeader, Segmented, Tag, useLoad } from "../parts";
import { devDialog, navigate } from "../router";
import { useShared } from "../store";
import type {
  AdminMachine,
  AdminOwnerDevice,
  AdminOwnerManager,
  AdminOwnerOverviewResponse,
  AdminOwnerSession,
  AdminOwnerShare,
  AdminOwnerSubjectDetail,
  AdminSessionAttributionAudit,
  AdminSessionRow,
  AdminSessionsResponse,
  MachinesView,
  OwnerSubject,
} from "../types";

type Tab = "owners" | "claim";
type SessionFilter = "all" | "unbound" | "owned";

const KIND_ICON: Record<string, AdminIconName> = { phone: "phone", watch: "pulse", link: "link", web: "web", other: "web" };
const CREATE_OWNER_REASON = "Created owner subject from hub admin Sharing page";
const BIND_MANAGER_REASON = "Bound assistant manager to owner subject from hub admin Sharing page";
const UNBIND_MANAGER_REASON = "Unbound assistant manager from owner subject from hub admin Sharing page";
const COLLAPSE_LIMIT = 5;

function initialTab(): Tab {
  const tab = new URLSearchParams(location.search).get("tab");
  return tab === "claim" ? "claim" : "owners";
}

function shareStatusTone(status: string): "green" | "red" | "gray" {
  if (status === "active") return "green";
  if (status === "revoked") return "red";
  return "gray";
}

function shareStatusLabel(status: string): string {
  if (status === "active") return t("admin-pages-sharing.share_status_active");
  if (status === "revoked") return t("admin-pages-sharing.share_status_revoked");
  return t("admin-pages-sharing.share_status_expired");
}

function publicationLabel(pub: string): string {
  if (pub === "live") return t("admin-pages-sharing.share_pub_live");
  if (pub === "paused") return t("admin-pages-sharing.share_pub_paused");
  return t("admin-pages-sharing.share_pub_frozen");
}

function sessionDisplayTitle(title: string): string {
  return title.trim() || t("admin-pages-sharing.session_untitled");
}

function attributionTagLabel(actorKind?: string): string {
  if (actorKind === "owner_self_claim") return t("admin-pages-sharing.attribution_self_claimed");
  if (actorKind === "candidate_device") return t("admin-pages-sharing.attribution_candidate_confirmed");
  if (actorKind === "admin") return t("admin-pages-sharing.attribution_admin");
  return "";
}

export function Sharing() {
  const [tab, setTab] = useState<Tab>(initialTab);
  const { mesh } = useShared();
  const overviewLoad = useLoad(getOwnerSubjectsOverview);
  const machinesLoad = useLoad(() => adminApi<MachinesView>("/machines"));

  const [creatingOwner, setCreatingOwner] = useState(() => devDialog() === "create");
  const [bindingManager, setBindingManager] = useState<AdminOwnerManager | null>(null);
  const [unbindingManager, setUnbindingManager] = useState<AdminOwnerManager | null>(null);
  const [revokingShare, setRevokingShare] = useState<{ share: AdminOwnerShare; ownerLabel: string } | null>(null);

  const refused = overviewLoad.error instanceof AdminError && overviewLoad.error.code === "member_hub";
  const member = refused || mesh?.role === "member";

  const subjects = overviewLoad.data?.subjects ?? [];
  const machines = useMemo(
    () => (machinesLoad.data?.machines ?? []).filter((m) => m.state !== "pending_remove"),
    [machinesLoad.data],
  );

  const switchTab = (next: Tab) => {
    setTab(next);
    const params = new URLSearchParams(location.search);
    if (next === "claim") params.set("tab", "claim");
    else params.delete("tab");
    const qs = params.toString();
    history.replaceState(null, "", `/admin/sharing${qs ? `?${qs}` : ""}`);
  };

  const handleSubjectCreated = useCallback(
    (created: OwnerSubject) => {
      overviewLoad.set((cur) => {
        if (!cur) return cur;
        if (cur.subjects.some((s) => s.owner_subject === created.owner_subject)) return cur;
        return {
          ...cur,
          subjects: [...cur.subjects, { ...created, devices: [], sessions: [], shares: [] }],
        };
      });
    },
    [overviewLoad],
  );

  return (
    <>
      <PageHeader
        title={t("admin-nav.sharing")}
        subtitle={t("admin-pages-sharing.subtitle")}
        right={
          !member && tab === "owners" && (
            <Button tone="primary" onClick={() => setCreatingOwner(true)}>
              <AdminIcon name="plus" size={13} />
              {t("admin-pages-sharing.new_owner")}
            </Button>
          )
        }
      />

      {member ? (
        <Card>
          <EmptyState
            icon="mesh"
            title={
              mesh?.role === "member"
                ? t("admin-pages-sharing.managed_by_named", { name: centerName(mesh) })
                : t("admin-pages-sharing.managed_by_primary")
            }
          >
            {t("admin-pages-sharing.member_detail")}
          </EmptyState>
        </Card>
      ) : (
        <>
          <div className="mb-5 flex flex-wrap items-center justify-between gap-2">
            <Segmented<Tab>
              value={tab}
              onChange={switchTab}
              label={t("admin-pages-sharing.tabs_label")}
              options={[
                { value: "owners", label: t("admin-pages-sharing.tab_owners"), icon: "shield" },
                { value: "claim", label: t("admin-pages-sharing.tab_claim"), icon: "link" },
              ]}
            />
          </div>

          {tab === "owners" ? (
            <OwnersTab
              data={overviewLoad.data}
              error={overviewLoad.error}
              loading={overviewLoad.loading}
              onRetry={overviewLoad.reload}
              onCreate={() => setCreatingOwner(true)}
              onBindManager={setBindingManager}
              onUnbindManager={setUnbindingManager}
              onRevokeShare={(share, ownerLabel) => setRevokingShare({ share, ownerLabel })}
            />
          ) : (
            <SessionsTab
              machines={machines}
              machinesLoading={machinesLoad.loading}
              machinesError={machinesLoad.error}
              onRetryMachines={machinesLoad.reload}
            />
          )}
        </>
      )}

      <CreateOwnerDialog
        open={creatingOwner && !member}
        defaultName={subjects.length === 0 ? t("admin-pages-sharing.default_owner_name") : ""}
        onClose={() => setCreatingOwner(false)}
        onCreated={(created) => {
          handleSubjectCreated(created);
          setCreatingOwner(false);
        }}
      />

      <BindManagerDialog
        manager={member ? null : bindingManager}
        subjects={subjects}
        onClose={() => setBindingManager(null)}
        onCreateOwner={() => {
          setBindingManager(null);
          setCreatingOwner(true);
        }}
        onConflict={() => {
          setBindingManager(null);
          overviewLoad.reload();
        }}
        onBound={() => {
          setBindingManager(null);
          overviewLoad.reload();
        }}
      />

      <UnbindManagerDialog
        manager={member ? null : unbindingManager}
        onClose={() => setUnbindingManager(null)}
        onConflict={() => {
          setUnbindingManager(null);
          overviewLoad.reload();
        }}
        onUnbound={() => {
          setUnbindingManager(null);
          overviewLoad.reload();
        }}
      />

      <RevokeShareDialog
        target={member ? null : revokingShare}
        onClose={() => setRevokingShare(null)}
        onConflict={() => {
          setRevokingShare(null);
          overviewLoad.reload();
        }}
        onRevoked={(shareId, revision) => {
          overviewLoad.set((cur) => {
            if (!cur) return cur;
            return {
              ...cur,
              subjects: cur.subjects.map((sub) => ({
                ...sub,
                shares: sub.shares.map((sh) => (sh.share_id === shareId ? { ...sh, status: "revoked", revision } : sh)),
              })),
            };
          });
          setRevokingShare(null);
          overviewLoad.reload();
        }}
      />
    </>
  );
}

function OwnersTab({
  data,
  error,
  loading,
  onRetry,
  onCreate,
  onBindManager,
  onUnbindManager,
  onRevokeShare,
}: {
  data: AdminOwnerOverviewResponse | undefined;
  error: unknown;
  loading: boolean;
  onRetry: () => void;
  onCreate: () => void;
  onBindManager: (m: AdminOwnerManager) => void;
  onUnbindManager: (m: AdminOwnerManager) => void;
  onRevokeShare: (sh: AdminOwnerShare, ownerLabel: string) => void;
}) {
  if (!data) {
    return loading ? <Loader /> : <ErrorBox error={error} onRetry={onRetry} />;
  }
  const managers = data.managers ?? [];
  return (
    <>
      {data.inventory_partial && (
        <Notice tone="orange" icon="alert" title={t("admin-pages-sharing.partial_notice_title")}>
          {t("admin-pages-sharing.partial_notice_body")}
        </Notice>
      )}
      {managers.length > 0 && (
        <Card title={t("admin-pages-sharing.section_managers")} footer={t("admin-pages-sharing.managers_footer")}>
          {managers.map((mgr) => (
            <ManagerBindingRow
              key={mgr.id}
              manager={mgr}
              onBind={() => onBindManager(mgr)}
              onUnbind={() => onUnbindManager(mgr)}
            />
          ))}
        </Card>
      )}
      {!!data.attribution_audits?.length && <AttributionHistory entries={data.attribution_audits} />}
      {data.subjects.length === 0 ? (
        <Card>
          <EmptyState
            icon="shield"
            title={t("admin-pages-sharing.empty_owners_title")}
            action={
              <Button tone="primary" onClick={onCreate}>
                <AdminIcon name="plus" size={13} />
                {t("admin-pages-sharing.new_owner")}
              </Button>
            }
          >
            {t("admin-pages-sharing.empty_owners_detail")}
          </EmptyState>
        </Card>
      ) : (
        <>
          {data.subjects.map((subject) => (
            <OwnerCard
              key={subject.owner_subject}
              subject={subject}
              onRevokeShare={(sh) => onRevokeShare(sh, subject.label)}
            />
          ))}
        </>
      )}
      <p className="px-1 text-submeta leading-relaxed text-ink-3">{t("admin-pages-sharing.owners_footer")}</p>
    </>
  );
}

function ManagerBindingRow({
  manager,
  onBind,
  onUnbind,
}: {
  manager: AdminOwnerManager;
  onBind: () => void;
  onUnbind: () => void;
}) {
  const bound = Boolean(manager.owner_subject);
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3">
      <div className="min-w-[180px] flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <Dot tone={manager.online ? "green" : "gray"} />
          <span className="truncate text-meta font-medium text-ink">{manager.name || manager.id}</span>
          {!manager.online && <Tag tone="gray">{t("admin-pages-sharing.computer_offline")}</Tag>}
          {manager.online && !manager.sharing_capable && (
            <Tag tone="orange">{t("admin-pages-sharing.manager_update_needed")}</Tag>
          )}
          <Tag tone={bound ? "green" : "gray"}>
            {bound
              ? manager.owner_label
                ? t("admin-pages-sharing.owner_status_owned", { owner: manager.owner_label })
                : t("admin-pages-sharing.owner_status_owned_unknown")
              : t("admin-pages-sharing.owner_status_unbound")}
          </Tag>
          {bound && manager.auto_bound && (
            <Tag tone="gray">{t("admin-pages-sharing.manager_auto_bound")}</Tag>
          )}
        </div>
        {bound && manager.bound_at && (
          <div className="mt-0.5 text-submeta text-ink-3">
            {t(manager.auto_bound ? "admin-pages-sharing.manager_bound_auto_at" : "admin-pages-sharing.manager_bound_at", {
              time: dateTime(manager.bound_at),
            })}
          </div>
        )}
      </div>
      <div className="flex shrink-0 flex-wrap items-center gap-1.5">
        {!bound && (
          <Button size="sm" tone="primary" onClick={onBind}>
            {t("admin-pages-sharing.bind_manager")}
          </Button>
        )}
        {bound && (
          <Button size="sm" tone="danger" onClick={onUnbind}>
            {t("admin-pages-sharing.unbind_manager")}
          </Button>
        )}
      </div>
    </div>
  );
}

function OwnerCard({
  subject,
  onRevokeShare,
}: {
  subject: AdminOwnerSubjectDetail;
  onRevokeShare: (sh: AdminOwnerShare) => void;
}) {
  const [showAllSessions, setShowAllSessions] = useState(false);
  const [showAllShares, setShowAllShares] = useState(false);

  const visibleSessions = showAllSessions ? subject.sessions : subject.sessions.slice(0, COLLAPSE_LIMIT);
  const visibleShares = showAllShares ? subject.shares : subject.shares.slice(0, COLLAPSE_LIMIT);

  return (
    <Card
      title={
        <span className="inline-flex flex-wrap items-center gap-2">
          <span className="text-card-title font-semibold text-ink">{subject.label}</span>
          <Tag tone="gray">{t("admin-pages-sharing.owner_revision", { revision: subject.revision })}</Tag>
          <span className="text-submeta font-normal text-ink-3">
            {t("admin-pages-sharing.owner_summary", {
              devices: subject.devices.length,
              sessions: subject.sessions.length,
              shares: subject.shares.length,
            })}
          </span>
        </span>
      }
    >
      {/* Bound devices */}
      <div className="px-4 py-3">
        <div className="mb-2 flex items-center justify-between gap-2">
          <div className="text-label font-medium text-ink-2">{t("admin-pages-sharing.section_devices")}</div>
          {subject.devices.length === 0 && (
            <Button size="sm" tone="quiet" onClick={() => navigate("devices")}>
              {t("admin-pages-sharing.open_devices")}
            </Button>
          )}
        </div>
        {subject.devices.length === 0 ? (
          <p className="text-submeta text-ink-3">{t("admin-pages-sharing.no_devices")}</p>
        ) : (
          <div className="space-y-1.5">
            {subject.devices.map((dev) => (
              <OwnerDeviceRow key={dev.credential_id} dev={dev} />
            ))}
          </div>
        )}
      </div>

      {/* Attributed sessions */}
      <div className="px-4 py-3">
        <div className="mb-2 text-label font-medium text-ink-2">{t("admin-pages-sharing.section_sessions")}</div>
        {subject.sessions.length === 0 ? (
          <p className="text-submeta text-ink-3">{t("admin-pages-sharing.no_sessions")}</p>
        ) : (
          <>
            <div className="space-y-1.5">
              {visibleSessions.map((sess) => (
                <OwnerSessionRow key={`${sess.machine_id}:${sess.session_id}`} sess={sess} />
              ))}
            </div>
            {subject.sessions.length > COLLAPSE_LIMIT && (
              <div className="mt-2">
                <Button size="sm" tone="quiet" onClick={() => setShowAllSessions((v) => !v)}>
                  {showAllSessions
                    ? t("admin-pages-sharing.show_fewer")
                    : t("admin-pages-sharing.show_all", { count: subject.sessions.length })}
                </Button>
              </div>
            )}
          </>
        )}
      </div>

      {/* Tokenless sharing links */}
      <div className="px-4 py-3">
        <div className="mb-2 text-label font-medium text-ink-2">{t("admin-pages-sharing.section_shares")}</div>
        {subject.shares.length === 0 ? (
          <p className="text-submeta text-ink-3">{t("admin-pages-sharing.no_shares")}</p>
        ) : (
          <>
            <div className="space-y-1.5">
              {visibleShares.map((sh) => (
                <OwnerShareRow key={sh.share_id} sh={sh} onRevoke={() => onRevokeShare(sh)} />
              ))}
            </div>
            {subject.shares.length > COLLAPSE_LIMIT && (
              <div className="mt-2">
                <Button size="sm" tone="quiet" onClick={() => setShowAllShares((v) => !v)}>
                  {showAllShares
                    ? t("admin-pages-sharing.show_fewer")
                    : t("admin-pages-sharing.show_all", { count: subject.shares.length })}
                </Button>
              </div>
            )}
          </>
        )}
      </div>
    </Card>
  );
}

function OwnerDeviceRow({ dev }: { dev: AdminOwnerDevice }) {
  const active = dev.status === "active";
  return (
    <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 rounded-control bg-inset px-3 py-2 shadow-hairline">
      <AdminIcon name={KIND_ICON[dev.kind] ?? "key"} size={14} className="shrink-0 text-ink-3" />
      <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{dev.name}</span>
      <Tag tone={active ? "green" : "gray"}>
        {active ? t("admin-pages-sharing.device_active") : t("admin-pages-sharing.device_revoked")}
      </Tag>
      <span className="text-submeta text-ink-3">{deviceKindLabel(dev.kind)}</span>
      <span className="text-submeta text-ink-3">·</span>
      <span className="text-submeta text-ink-3">
        {!active && dev.revoked_at
          ? t("admin-pages-sharing.device_revoked_at", { time: dateTime(dev.revoked_at) })
          : dev.last_seen
            ? t("admin-pages-sharing.device_used_ago", { ago: ago(dev.last_seen) })
            : t("admin-pages-sharing.device_never_used")}
      </span>
    </div>
  );
}

function OwnerSessionRow({ sess }: { sess: AdminOwnerSession }) {
  const attrLabel = attributionTagLabel(sess.attribution_actor_kind);
  return (
    <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1 rounded-control bg-inset px-3 py-2 shadow-hairline">
      <AdminIcon name="machine" size={14} className="shrink-0 text-ink-3" />
      <span className="min-w-0 flex-1 truncate text-meta text-ink">{sessionDisplayTitle(sess.title)}</span>
      {attrLabel && <Tag tone="gray">{attrLabel}</Tag>}
      <Tag tone="gray">{sess.machine_name}</Tag>
      <span className="text-submeta text-ink-3">
        {sess.updated_at
          ? t("admin-pages-sharing.session_active_ago", { ago: ago(sess.updated_at) })
          : sess.attributed_at
            ? t("admin-pages-sharing.session_claimed_at", { time: dateTime(sess.attributed_at) })
            : ""}
      </span>
    </div>
  );
}

function attributionAuditSummary(entry: AdminSessionAttributionAudit): string {
  const title = sessionDisplayTitle(entry.session_title ?? "");
  const owner = entry.owner_label || t("admin-pages-sharing.owner_status_owned_unknown");
  if (entry.actor_kind === "owner_self_claim") {
    return entry.device_name
      ? t("admin-pages-sharing.audit_summary_self_claimed_on", { title, owner, device: entry.device_name })
      : t("admin-pages-sharing.audit_summary_self_claimed", { title, owner });
  }
  if (entry.actor_kind === "candidate_device") {
    return entry.device_name
      ? t("admin-pages-sharing.audit_summary_candidate_confirmed_on", { title, owner, device: entry.device_name })
      : t("admin-pages-sharing.audit_summary_candidate_confirmed", { title, owner });
  }
  return t("admin-pages-sharing.audit_summary_admin_attributed", { title, owner });
}

function AttributionHistory({ entries }: { entries: AdminSessionAttributionAudit[] }) {
  const [showAll, setShowAll] = useState(false);
  const visible = showAll ? entries : entries.slice(0, COLLAPSE_LIMIT);
  return (
    <Card title={t("admin-pages-sharing.section_audit")}>
      <div className="space-y-1.5 px-4 py-3" data-sharing-audit-log>
        {visible.map((entry) => (
          <div key={entry.audit_id} className="flex flex-wrap items-center gap-2 rounded-control bg-inset px-3 py-2 shadow-hairline">
            <Tag tone={entry.actor_kind === "owner_self_claim" ? "accent" : "gray"}>{attributionTagLabel(entry.actor_kind)}</Tag>
            <span className="min-w-0 flex-1 text-meta text-ink">{attributionAuditSummary(entry)}</span>
            {entry.machine_name && <Tag tone="gray">{entry.machine_name}</Tag>}
            <span className="text-submeta text-ink-3">{dateTime(entry.created_at)}</span>
          </div>
        ))}
        {entries.length > COLLAPSE_LIMIT && (
          <Button size="sm" tone="quiet" onClick={() => setShowAll((visible) => !visible)}>
            {showAll ? t("admin-pages-sharing.show_fewer") : t("admin-pages-sharing.show_all", { count: entries.length })}
          </Button>
        )}
      </div>
    </Card>
  );
}

function OwnerShareRow({ sh, onRevoke }: { sh: AdminOwnerShare; onRevoke: () => void }) {
  const isAssistant = sh.target_kind === "assistant";
  return (
    <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1.5 rounded-control bg-inset px-3 py-2 shadow-hairline">
      <AdminIcon name="link" size={14} className="shrink-0 text-ink-3" />
      <div className="min-w-[160px] flex-1">
        <div className="flex flex-wrap items-center gap-1.5">
          <span className="truncate text-meta text-ink">{sessionDisplayTitle(sh.session_title)}</span>
          <Tag tone={isAssistant ? "accent" : "gray"}>
            {isAssistant ? t("admin-pages-sharing.share_kind_assistant") : t("admin-pages-sharing.share_kind_agent")}
          </Tag>
          {sh.machine_name && <Tag tone="gray">{sh.machine_name}</Tag>}
          <Tag tone={shareStatusTone(sh.status)}>{shareStatusLabel(sh.status)}</Tag>
        </div>
        <div className="mt-0.5 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-submeta text-ink-3">
          <span>{publicationLabel(sh.publication_status)}</span>
          <span>·</span>
          <span>{t("admin-pages-sharing.share_selected_count", { count: sh.selection_count })}</span>
          <span>·</span>
          <span>{t("admin-pages-sharing.share_expires", { time: dateTime(sh.expires_at) })}</span>
        </div>
      </div>
      {sh.status === "active" && (
        <Button size="sm" tone="danger" onClick={onRevoke}>
          {t("admin-pages-sharing.revoke_share")}
        </Button>
      )}
    </div>
  );
}

function CreateOwnerDialog({
  open,
  defaultName,
  onClose,
  onCreated,
}: {
  open: boolean;
  defaultName: string;
  onClose: () => void;
  onCreated: (s: OwnerSubject) => void;
}) {
  const [label, setLabel] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!open) return;
    setLabel(defaultName);
    setError("");
    setBusy(false);
  }, [open, defaultName]);

  const trimmed = label.trim();
  const submit = async () => {
    if (!trimmed || busy) return;
    setBusy(true);
    setError("");
    try {
      const created = await createOwnerSubject(trimmed, CREATE_OWNER_REASON);
      toast(t("admin-pages-sharing.owner_created_toast", { name: created.label }), "ok");
      onCreated(created);
    } catch (e) {
      const msg = errorText(e);
      setError(msg);
      toast(msg, "error");
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={() => !busy && onClose()}
      title={t("admin-pages-sharing.create_dialog_title")}
      width={440}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("admin-parts.cancel")}
          </Button>
          <Button tone="primary" busy={busy} disabled={!trimmed || busy} onClick={() => void submit()}>
            {t("admin-pages-sharing.create")}
          </Button>
        </>
      }
    >
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        <p className="text-meta leading-relaxed text-ink-2">{t("admin-pages-sharing.create_dialog_intro")}</p>
        <Field
          label={t("admin-pages-sharing.owner_name_label")}
          placeholder={t("admin-pages-sharing.owner_name_placeholder")}
          hint={t("admin-pages-sharing.owner_name_hint")}
          value={label}
          onChange={setLabel}
          maxLength={120}
          disabled={busy}
          autoFocus
        />
        {error && <p className="text-label leading-relaxed text-red">{error}</p>}
      </form>
    </Dialog>
  );
}

function BindManagerDialog({
  manager,
  subjects,
  onClose,
  onCreateOwner,
  onConflict,
  onBound,
}: {
  manager: AdminOwnerManager | null;
  subjects: AdminOwnerSubjectDetail[];
  onClose: () => void;
  onCreateOwner: () => void;
  onConflict: () => void;
  onBound: () => void;
}) {
  const [selectedOwner, setSelectedOwner] = useState("");
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!manager) return;
    setSelectedOwner(manager.owner_subject ?? subjects[0]?.owner_subject ?? "");
    setReason("");
    setError("");
    setBusy(false);
  }, [manager, subjects]);

  const canSubmit = Boolean(manager && selectedOwner && reason.trim().length <= 1000 && !busy);
  const submit = async () => {
    if (!manager || !canSubmit) return;
    setBusy(true);
    setError("");
    try {
      await bindManagerOwner(manager.id, selectedOwner, manager.binding_revision, reason.trim() || BIND_MANAGER_REASON);
      const ownerName = subjects.find((s) => s.owner_subject === selectedOwner)?.label ?? "";
      toast(t("admin-pages-sharing.manager_bound_toast", { name: manager.name || manager.id, owner: ownerName }), "ok");
      onBound();
    } catch (e) {
      const msg = errorText(e);
      setError(msg);
      toast(msg, "error");
      if (e instanceof AdminError && e.status === 409) onConflict();
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={Boolean(manager)}
      onClose={() => !busy && onClose()}
      title={manager ? t("admin-pages-sharing.bind_manager_dialog_title", { name: manager.name || manager.id }) : ""}
      width={460}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("admin-parts.cancel")}
          </Button>
          {subjects.length === 0 ? (
            <Button tone="primary" onClick={onCreateOwner}>
              {t("admin-pages-sharing.new_owner")}
            </Button>
          ) : (
            <Button tone="primary" busy={busy} disabled={!canSubmit} onClick={() => void submit()}>
              {t("admin-pages-sharing.bind_manager_confirm")}
            </Button>
          )}
        </>
      }
    >
      <div className="space-y-4">
        <p className="text-meta leading-relaxed text-ink-2">{t("admin-pages-sharing.bind_manager_dialog_intro")}</p>
        {subjects.length === 0 ? (
          <p className="text-meta text-ink-3">{t("admin-pages-sharing.bind_manager_no_owners")}</p>
        ) : (
          <fieldset className="space-y-2">
            <legend className="mb-1 text-label font-medium text-ink-2">
              {t("admin-pages-sharing.bind_manager_owner_legend")}
            </legend>
            {subjects.map((sub) => (
              <label
                key={sub.owner_subject}
                className="flex cursor-pointer items-center gap-2.5 rounded-control bg-inset px-3 py-2 text-meta text-ink shadow-hairline"
              >
                <input
                  type="radio"
                  name="bind-manager-owner"
                  value={sub.owner_subject}
                  checked={selectedOwner === sub.owner_subject}
                  disabled={busy}
                  onChange={() => setSelectedOwner(sub.owner_subject)}
                />
                <span className="flex-1 truncate font-medium">{sub.label}</span>
              </label>
            ))}
          </fieldset>
        )}
        {subjects.length > 0 && (
          <Field
            label={t("admin-pages-sharing.audit_note_optional_label")}
            placeholder={t("admin-pages-sharing.audit_note_optional_placeholder")}
            value={reason}
            onChange={setReason}
            maxLength={1000}
            disabled={busy}
          />
        )}
        {error && <p className="text-label leading-relaxed text-red">{error}</p>}
      </div>
    </Dialog>
  );
}

function UnbindManagerDialog({
  manager,
  onClose,
  onConflict,
  onUnbound,
}: {
  manager: AdminOwnerManager | null;
  onClose: () => void;
  onConflict: () => void;
  onUnbound: () => void;
}) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!manager) return;
    setReason("");
    setError("");
    setBusy(false);
  }, [manager]);

  const submit = async () => {
    if (!manager || busy || reason.trim().length > 1000) return;
    setBusy(true);
    setError("");
    try {
      await unbindManagerOwner(manager.id, manager.binding_revision, reason.trim() || UNBIND_MANAGER_REASON);
      toast(t("admin-pages-sharing.manager_unbound_toast", { name: manager.name || manager.id }), "ok");
      onUnbound();
    } catch (e) {
      const msg = errorText(e);
      setError(msg);
      toast(msg, "error");
      if (e instanceof AdminError && e.status === 409) onConflict();
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={Boolean(manager)}
      onClose={() => !busy && onClose()}
      title={manager ? t("admin-pages-sharing.unbind_manager_dialog_title", { name: manager.name || manager.id }) : ""}
      width={440}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("admin-parts.cancel")}
          </Button>
          <Button tone="danger" busy={busy} disabled={busy || reason.trim().length > 1000} onClick={() => void submit()}>
            {t("admin-pages-sharing.unbind_manager_confirm")}
          </Button>
        </>
      }
    >
      <div className="space-y-4">
        <p className="text-meta leading-relaxed text-ink-2">{t("admin-pages-sharing.unbind_manager_dialog_intro")}</p>
        <Field
          label={t("admin-pages-sharing.audit_note_optional_label")}
          placeholder={t("admin-pages-sharing.audit_note_optional_placeholder")}
          value={reason}
          onChange={setReason}
          maxLength={1000}
          disabled={busy}
        />
        {error && <p className="text-label leading-relaxed text-red">{error}</p>}
      </div>
    </Dialog>
  );
}

function RevokeShareDialog({
  target,
  onClose,
  onConflict,
  onRevoked,
}: {
  target: { share: AdminOwnerShare; ownerLabel: string } | null;
  onClose: () => void;
  onConflict: () => void;
  onRevoked: (shareId: string, revision: number) => void;
}) {
  const [reason, setReason] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => {
    if (!target) return;
    setReason("");
    setError("");
    setBusy(false);
  }, [target]);

  const trimmed = reason.trim();
  const canSubmit = Boolean(target && trimmed.length > 0 && trimmed.length <= 1000 && !busy);

  const submit = async () => {
    if (!target || !canSubmit) return;
    setBusy(true);
    setError("");
    const { share } = target;
    try {
      const res = await revokeAdminShare(share.share_id, {
        ...(share.manager_id ? { manager_id: share.manager_id } : {}),
        expected_revision: share.revision ?? 1,
        reason: trimmed,
      });
      toast(t("admin-pages-sharing.share_revoked_toast", { title: sessionDisplayTitle(share.session_title) }), "ok");
      onRevoked(res.share_id, res.revision);
    } catch (e) {
      const msg = errorText(e);
      setError(msg);
      toast(msg, "error");
      if (e instanceof AdminError && e.status === 409) onConflict();
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={Boolean(target)}
      onClose={() => !busy && onClose()}
      title={t("admin-pages-sharing.revoke_dialog_title")}
      width={460}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={onClose}>
            {t("admin-parts.cancel")}
          </Button>
          <Button tone="danger" busy={busy} disabled={!canSubmit} onClick={() => void submit()}>
            {t("admin-pages-sharing.revoke_confirm_submit")}
          </Button>
        </>
      }
    >
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        {target && (
          <p className="text-meta leading-relaxed text-ink-2">
            {t("admin-pages-sharing.revoke_dialog_intro", {
              title: sessionDisplayTitle(target.share.session_title),
              owner: target.ownerLabel,
            })}
          </p>
        )}
        <Field
          label={t("admin-pages-sharing.revoke_reason_label")}
          placeholder={t("admin-pages-sharing.revoke_reason_placeholder")}
          hint={t("admin-pages-sharing.revoke_reason_hint")}
          value={reason}
          onChange={setReason}
          multiline
          maxLength={1000}
          disabled={busy}
          autoFocus
        />
        {error && <p className="text-label leading-relaxed text-red">{error}</p>}
      </form>
    </Dialog>
  );
}

function SessionsTab({
  machines,
  machinesLoading,
  machinesError,
  onRetryMachines,
}: {
  machines: AdminMachine[];
  machinesLoading: boolean;
  machinesError: unknown;
  onRetryMachines: () => void;
}) {
  const [selectedMachine, setSelectedMachine] = useState("");
  const [search, setSearch] = useState("");
  const [filter, setFilter] = useState<SessionFilter>("all");

  // Pick the first online computer by default (or the first computer if none is online).
  useEffect(() => {
    if (machines.length === 0) {
      setSelectedMachine("");
      return;
    }
    if (selectedMachine && machines.some((m) => m.id === selectedMachine)) return;
    const online = machines.find((m) => m.online) ?? machines[0];
    setSelectedMachine(online.id);
  }, [machines, selectedMachine]);

  const sessionsLoad = useLoad<AdminSessionsResponse | null>(
    () => (selectedMachine ? getAdminSessions(selectedMachine) : Promise.resolve(null)),
    [selectedMachine],
  );

  const filteredSessions = useMemo(() => {
    const list = sessionsLoad.data?.sessions ?? [];
    const q = search.trim().toLowerCase();
    return list.filter((s) => {
      if (filter === "unbound" && s.owner_subject) return false;
      if (filter === "owned" && !s.owner_subject) return false;
      if (!q) return true;
      return (
        s.title.toLowerCase().includes(q) ||
        (s.owner_label ?? "").toLowerCase().includes(q) ||
        (s.claim_candidate_label ?? "").toLowerCase().includes(q) ||
        (s.agent ?? "").toLowerCase().includes(q) ||
        (s.agent_label ?? "").toLowerCase().includes(q)
      );
    });
  }, [sessionsLoad.data, search, filter]);

  if (machinesLoading && machines.length === 0) return <Loader />;
  if (machinesError && machines.length === 0) return <ErrorBox error={machinesError} onRetry={onRetryMachines} />;
  if (machines.length === 0) {
    return (
      <Card>
        <EmptyState icon="machine" title={t("admin-pages-sharing.no_computers_title")}>
          {t("admin-pages-sharing.no_computers_detail")}
        </EmptyState>
      </Card>
    );
  }

  return (
    <>
      <Notice tone="gray" icon="info" title={t("admin-pages-sharing.claim_intro_title")}>
        {t("admin-pages-sharing.claim_intro_body")}
      </Notice>

      {/* Computer picker (no manual ID entry) + search & filter */}
      <div className="mb-4 space-y-3">
        <div>
          <div className="mb-1.5 text-label font-medium text-ink-2">{t("admin-pages-sharing.computer_label")}</div>
          <div className="flex flex-wrap gap-1.5" role="radiogroup" aria-label={t("admin-pages-sharing.computer_label")}>
            {machines.map((m) => {
              const active = m.id === selectedMachine;
              return (
                <button
                  key={m.id}
                  type="button"
                  role="radio"
                  aria-checked={active}
                  onClick={() => setSelectedMachine(m.id)}
                  className={cx(
                    "inline-flex h-8 items-center gap-2 rounded-control px-3 text-meta transition-colors",
                    active ? "bg-surface font-medium text-ink shadow-btn" : "bg-inset text-ink-2 shadow-hairline hover:text-ink",
                  )}
                >
                  <Dot tone={m.online ? "green" : "gray"} />
                  <span>{m.name || m.id}</span>
                  {!m.online && <span className="text-submeta text-ink-3">({t("admin-pages-sharing.computer_offline")})</span>}
                </button>
              );
            })}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-2">
          <div className="relative min-w-[220px] flex-1">
            <AdminIcon name="search" size={14} className="pointer-events-none absolute top-1/2 left-3 -translate-y-1/2 text-ink-3" />
            <input
              type="search"
              aria-label={t("admin-pages-sharing.search_label")}
              placeholder={t("admin-pages-sharing.search_placeholder")}
              value={search}
              onChange={(e) => setSearch(e.target.value)}
              className="h-9 w-full rounded-control bg-inset pr-3 pl-8 text-meta text-ink shadow-hairline outline-none placeholder:text-ink-3 focus:shadow-[0_0_0_1px_var(--line-strong),0_0_0_3px_var(--accent-tint)]"
            />
          </div>
          <Segmented<SessionFilter>
            value={filter}
            onChange={setFilter}
            label={t("admin-pages-sharing.filter_label")}
            options={[
              { value: "all", label: t("admin-pages-sharing.filter_all") },
              { value: "unbound", label: t("admin-pages-sharing.filter_unbound") },
              { value: "owned", label: t("admin-pages-sharing.filter_owned") },
            ]}
          />
          <Button size="sm" tone="quiet" onClick={sessionsLoad.reload} disabled={sessionsLoad.loading}>
            <AdminIcon name="retry" size={13} />
            {t("admin-pages-sharing.refresh")}
          </Button>
        </div>
      </div>

      {sessionsLoad.data?.inventory_partial && (
        <Notice tone="orange" icon="alert" title={t("admin-pages-sharing.partial_notice_title")}>
          {t("admin-pages-sharing.partial_notice_body")}
        </Notice>
      )}

      {sessionsLoad.loading && !sessionsLoad.data ? (
        <Loader />
      ) : sessionsLoad.error ? (
        <ErrorBox error={sessionsLoad.error} onRetry={sessionsLoad.reload} />
      ) : (
        <Card title={t("admin-pages-sharing.sessions_count", { count: filteredSessions.length })}>
          {filteredSessions.length === 0 ? (
            <EmptyState icon="search" title={t("admin-pages-sharing.empty_sessions_title")}>
              {t("admin-pages-sharing.empty_sessions_detail")}
            </EmptyState>
          ) : (
            filteredSessions.map((s) => (
              <InventorySessionRow key={`${s.machine_id}:${s.session_id}`} row={s} />
            ))
          )}
        </Card>
      )}
    </>
  );
}

function InventorySessionRow({ row }: { row: AdminSessionRow }) {
  const owned = Boolean(row.owner_subject);
  const pending = !owned && Boolean(row.claim_candidate_subject);
  const agentName = row.agent_label || row.agent;
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3">
      <div className="min-w-[200px] flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="truncate text-meta font-medium text-ink">{sessionDisplayTitle(row.title)}</span>
          {agentName && <Tag tone="gray">{agentName}</Tag>}
          {owned && row.attribution_actor_kind && <Tag tone="gray">{attributionTagLabel(row.attribution_actor_kind)}</Tag>}
          {owned ? (
            <Tag tone="green">
              {row.owner_label
                ? t("admin-pages-sharing.owner_status_owned", { owner: row.owner_label })
                : t("admin-pages-sharing.owner_status_owned_unknown")}
            </Tag>
          ) : pending ? (
            <Tag tone="accent">
              {row.claim_candidate_label
                ? t("admin-pages-sharing.owner_status_pending", { owner: row.claim_candidate_label })
                : t("admin-pages-sharing.owner_status_pending_unknown")}
            </Tag>
          ) : (
            <Tag tone="orange">{t("admin-pages-sharing.owner_status_unbound")}</Tag>
          )}
        </div>
        <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-submeta text-ink-3">
          {row.updated_at && (
            <span title={dateTime(row.updated_at)}>{t("admin-pages-sharing.session_active_ago", { ago: ago(row.updated_at) })}</span>
          )}
          {pending && row.claim_recorded_at && (
            <span>{t("admin-pages-sharing.candidate_recorded_at", { time: dateTime(row.claim_recorded_at) })}</span>
          )}
        </div>
      </div>
    </div>
  );
}
