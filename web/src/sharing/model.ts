import { ShareError, type SharesClient } from "./client";
import type { Catalog, CreatePolicy, MessagePage, OwnershipClaimPreview, Preview, Selection, ShareMetadata, ShareOpenAt, SharingSite, UpdatePolicy } from "./types";
export interface SharingState {
  stage: "list" | "create" | "edit" | "created"; busy: boolean; error: string | null;
  catalog: Catalog | null; shares: ShareMetadata[]; target: ShareMetadata | null; canWiden: boolean; widenReason: string | null;
  selection: Selection; includeFuture: boolean; showTools: boolean; days: 1 | 3 | 7 | 30; expiresAt: string;
  replacing: boolean; sealed: MessagePage | null; removed: string[];
  preview: Preview | null; acknowledged: boolean; transportAcknowledged: boolean; publicURL: string | null;
  claimPreview: OwnershipClaimPreview | null; claimAcknowledged: boolean;
  site: SharingSite | null;
  copiedShare: string | null;
  openAt: ShareOpenAt;
}
function active(share: ShareMetadata) {
  return share.status === "active" && Date.parse(share.expires_at) > Date.now();
}
function withoutLink(share: ShareMetadata): ShareMetadata {
  const { public_url: _link, ...metadata } = share;
  return metadata;
}
function validLink(raw: string, site: SharingSite | null) {
  try {
    const url = new URL(raw);
    return (url.protocol === "https:" || url.protocol === "http:") &&
      (site ? site.origin === url.origin : url.origin !== location.origin) &&
      raw === url.origin + url.pathname && /^\/share\/[A-Za-z0-9_-]{64}$/.test(url.pathname);
  } catch { return false; }
}
export class SharingModel {
  state: SharingState = {
    stage: "list", busy: false, error: null, catalog: null, shares: [], target: null, canWiden: false, widenReason: null,
    selection: { mode: "all" }, includeFuture: false, showTools: false, days: 3, expiresAt: "", replacing: false, sealed: null, removed: [],
    preview: null, acknowledged: false, transportAcknowledged: false, publicURL: null,
    claimPreview: null, claimAcknowledged: false,
    site: null, copiedShare: null, openAt: "start",
  };
  private dead = false;
  private recoverable = new Set<string>();
  private epoch = 0;
  private prepared: { fingerprint: string; policy: CreatePolicy | UpdatePolicy } | null = null;
  constructor(readonly client: SharesClient, private readonly changed: () => void) {}
  get targetKind() { return this.client.targetKind; }
  dispose() { this.dead = true; this.epoch++; this.client.dispose(); this.state.publicURL = null; this.state.preview = null; this.state.catalog = null; this.state.sealed = null; this.state.shares = []; this.state.target = null; this.state.claimPreview = null; this.state.claimAcknowledged = false; this.prepared = null; }
  private emit() { if (!this.dead) this.changed(); }
  private async run(operation: () => Promise<void>) {
    if (this.dead || this.state.busy) return;
    this.state.busy = true; this.state.error = null; const epoch = this.epoch; this.emit();
    try { await operation(); }
    catch (e) {
      if (!this.dead && epoch === this.epoch) this.state.error = e instanceof ShareError ? e.code : "failure";
    } finally { if (!this.dead && epoch === this.epoch) { this.state.busy = false; this.emit(); } }
  }
  private valid() { if (this.dead || !this.client.valid()) throw new ShareError("scope_changed"); }
  private async readSite() {
    this.state.site = null;
    const site = await this.client.site();
    this.valid();
    if (!site.ready || !site.origin || publicBrowserOrigin(site.origin) !== site.origin || site.http !== site.origin.startsWith("http:")) {
      throw new ShareError("public_origin_unavailable");
    }
    this.state.site = site;
    return site;
  }
  private async loadCatalog() {
    this.state.site = null;
    const catalog = await this.client.catalog();
    this.valid();
    if (catalog.can_share && typeof catalog.requires_insecure_transport_ack === "boolean") {
      const site = await this.readSite();
      if (site.http !== catalog.requires_insecure_transport_ack) throw new ShareError("public_origin_unavailable");
    }
    this.state.catalog = catalog;
  }
  private invalidate() { this.state.preview = null; this.state.acknowledged = false; this.state.transportAcknowledged = false; this.prepared = null; }
  private invalidateClaim() { this.state.claimPreview = null; this.state.claimAcknowledged = false; }
  change(patch: Partial<Pick<SharingState, "selection" | "includeFuture" | "showTools" | "openAt" | "days" | "expiresAt" | "removed">>) {
    if (this.state.busy || this.dead) return;
    const next = this.client.targetKind === "assistant" && patch.showTools ? { ...patch, showTools: false } : patch;
    Object.assign(this.state, next); this.invalidate(); this.emit();
  }
  acknowledge(value: boolean) { this.state.acknowledged = value && this.previewValid(); this.emit(); }
  acknowledgeTransport(value: boolean) { this.state.transportAcknowledged = value && (this.previewValid() || this.directCreate()); this.emit(); }
  acknowledgeClaim(value: boolean) { this.state.claimAcknowledged = value && this.claimPreviewValid(); this.emit(); }
  claimPreviewValid() {
    const p = this.state.claimPreview;
    return !!p && !p.next_cursor && p.complete && Date.parse(p.expires_at) > Date.now() && this.client.valid();
  }
  canConfirmClaim() { return !this.state.busy && this.state.claimAcknowledged && this.claimPreviewValid(); }
  previewValid() {
    const p = this.state.preview;
    return !!p && !!p.preview_id && p.can_create !== false && !p.next_cursor && Date.parse(p.expires_at) > Date.now() && this.prepared?.fingerprint === JSON.stringify(this.policy()) && this.client.valid();
  }
  async list() {
    await this.run(async () => {
      this.state.copiedShare = null;
      this.state.publicURL = null;
      const { shares } = await this.client.list(); this.valid();
      this.recoverable.clear();
      this.state.shares = (shares ?? []).map((share) => {
        if (active(share) && share.public_url) this.recoverable.add(share.share_id);
        return withoutLink(share);
      });
      this.state.stage = "list"; this.invalidate(); this.invalidateClaim();
    });
  }
  hasLink(id: string) { return this.recoverable.has(id); }
  async recoverLink(id: string) {
    const selected = this.state.shares.find((share) => share.share_id === id);
    if (this.state.stage !== "list" || !selected || !active(selected)) return;
    await this.run(async () => {
      this.state.publicURL = null;
      this.state.copiedShare = null;
      const site = await this.readSite();
      const result = this.hasLink(id) ? await this.client.get(id) : await this.client.issueLink(id);
      this.valid();
      const url = "public_url" in result ? result.public_url : result.share.public_url;
      if (result.share.share_id !== id || !active(result.share) || !url || !validLink(url, site)) throw new ShareError("share_link_unrecoverable");
      this.recoverable.add(id);
      this.state.shares = this.state.shares.map((item) => item.share_id === id ? withoutLink(result.share) : item);
      this.state.publicURL = url;
      this.state.copiedShare = id;
    });
  }
  async beginCreate() {
    await this.run(async () => {
      this.state.stage = "create"; this.state.target = null; this.state.publicURL = null; this.state.catalog = null;
      this.state.openAt = "start"; this.state.removed = []; this.state.replacing = false;
      this.state.selection = { mode: "all" }; this.state.includeFuture = false; this.state.showTools = false; this.state.days = 3; this.invalidate(); this.invalidateClaim(); this.emit();
      await this.loadCatalog();
    });
  }
  async refreshCatalog() {
    await this.run(async () => { this.invalidate(); this.invalidateClaim(); this.state.selection = { mode: "all" }; this.state.catalog = null; await this.loadCatalog(); });
  }
  async claimDirect() {
    if (this.targetKind !== "agent" || this.state.catalog?.reason !== "ownership_unbound" || !this.state.catalog.can_claim) return;
    await this.run(async () => {
      await this.client.claimDirect();
      this.valid();
      this.invalidateClaim();
      this.invalidate();
      this.state.catalog = null;
      await this.loadCatalog();
    });
  }
  async loadClaimPreview() {
    await this.run(async () => {
      this.invalidateClaim();
      const preview = await this.client.claimPreview(); this.valid();
      this.state.claimPreview = preview;
    });
  }
  async moreClaimPreview() {
    const base = this.state.claimPreview;
    if (!base?.next_cursor) return;
    await this.run(async () => {
      const page = await this.client.claimPreview(base.verification_id, base.next_cursor!); this.valid();
      if (page.verification_id !== base.verification_id || page.verification_version !== base.verification_version || page.incarnation !== base.incarnation || page.expires_at !== base.expires_at || this.state.claimPreview !== base) {
        this.invalidateClaim();
        throw new ShareError("inspection_changed");
      }
      this.state.claimPreview = { ...page, preview: [...base.preview, ...page.preview] };
    });
  }
  async confirmClaim() {
    if (!this.canConfirmClaim()) return;
    const p = this.state.claimPreview!;
    await this.run(async () => {
      try {
        await this.client.claimConfirm(p.verification_id, p.verification_version); this.valid();
      } catch (e) {
        this.invalidateClaim();
        throw e;
      }
      this.invalidateClaim();
      this.invalidate();
      this.state.selection = { mode: "all" };
      await this.loadCatalog();
    });
  }
  async moreCatalog() {
    const base = this.state.catalog;
    if (!base?.snapshot_id || !base.next_cursor) return;
    await this.run(async () => {
      const page = await this.client.catalog(base.snapshot_id, base.next_cursor!); this.valid();
      if (page.snapshot_id !== base.snapshot_id || page.snapshot_version !== base.snapshot_version || this.state.catalog !== base) throw new ShareError("revision_conflict");
      this.state.catalog = { ...page, messages: [...base.messages, ...page.messages] };
    });
  }
  async edit(id: string) {
    await this.run(async () => {
      this.state.publicURL = null;
      this.state.copiedShare = null;
      this.state.site = null;
      const result = await this.client.get(id); this.valid();
      this.state.stage = "edit"; this.state.target = withoutLink(result.share); this.state.canWiden = result.can_widen; this.state.widenReason = result.reason;
      this.state.openAt = result.share.open_at === "latest" ? "latest" : "start";
      this.state.includeFuture = result.share.include_future; this.state.showTools = this.client.targetKind === "assistant" ? false : result.share.show_tools; this.state.expiresAt = result.share.expires_at;
      this.state.replacing = false; this.state.removed = []; this.state.catalog = null; this.state.sealed = null; this.invalidate(); this.emit();
      const messages = await this.client.messages(id); this.valid();
      if (messages.revision !== result.share.revision || messages.content_version !== result.share.content_version) throw new ShareError("revision_conflict");
      this.state.sealed = messages;
    });
  }
  async moreSealed() {
    const base = this.state.sealed; const target = this.state.target;
    if (!base?.next_cursor || !target) return;
    await this.run(async () => {
      const page = await this.client.messages(target.share_id, base.next_cursor!); this.valid();
      if (page.revision !== base.revision || page.content_version !== base.content_version) { this.state.sealed = null; this.state.removed = []; throw new ShareError("revision_conflict"); }
      this.state.sealed = { ...page, messages: [...base.messages, ...page.messages] };
    });
  }
  async replaceSelection() {
    if (!this.state.canWiden) return;
    await this.run(async () => {
      this.state.replacing = true; this.state.removed = []; this.state.selection = { mode: "all" }; this.invalidate();
      await this.loadCatalog();
    });
  }
  policy(): CreatePolicy | UpdatePolicy | null {
    const s = this.state, c = s.catalog;
    const selected = s.selection.mode === "individual" ? s.selection.message_ids.length > 0 && s.selection.message_ids.length <= 1000 : s.selection.mode === "from" ? !!s.selection.from_message_id : true;
    if (s.stage === "create" || s.replacing) {
      if (!c?.can_share || !c.complete || !c.snapshot_id || !c.snapshot_version || !c.expires_at || !(Date.parse(c.expires_at) > Date.now()) || !selected || (s.includeFuture && !c.can_include_future)) return null;
    }
    if (s.stage === "create" && c?.snapshot_id && c.snapshot_version) return {
      ...(s.site ? { open_at: s.openAt } : {}),
      snapshot_id: c.snapshot_id, snapshot_version: c.snapshot_version, selection: s.selection,
      include_future: s.includeFuture, show_tools: this.client.targetKind === "assistant" ? false : s.showTools, expires_in_days: s.days,
    };
    const target = s.target; if (!target || target.status !== "active") return null;
    const expiry = Date.parse(s.expiresAt);
    if (!Number.isFinite(expiry) || expiry <= Date.now() || expiry > Date.parse(target.created_at) + 30 * 86400000) return null;
    const update: UpdatePolicy = { expected_revision: target.revision };
    if (s.openAt !== (target.open_at ?? "start")) update.open_at = s.openAt;
    if (s.includeFuture !== target.include_future || (s.includeFuture && target.publication_status === "paused")) update.include_future = s.includeFuture;
    if (this.client.targetKind !== "assistant" && s.showTools !== target.show_tools) update.show_tools = s.showTools;
    if (expiry !== Date.parse(target.expires_at)) update.expires_at = new Date(expiry).toISOString();
    if (s.replacing && c?.snapshot_id && c.snapshot_version) Object.assign(update, { snapshot_id: c.snapshot_id, snapshot_version: c.snapshot_version, selection: s.selection });
    else if (s.removed.length) update.remove_message_ids = s.removed;
    if (this.needsPreviewFor(update)) {
      if (!s.canWiden || s.removed.length) return null;
      update.expected_content_version = target.content_version;
    }
    return Object.keys(update).length > 1 ? update : null;
  }
  private needsPreviewFor(policy: UpdatePolicy) {
    const target = this.state.target;
    return !!policy.selection || policy.show_tools === true || policy.include_future === true || (!!policy.expires_at && !!target && Date.parse(policy.expires_at) > Date.parse(target.expires_at));
  }
  needsPreview() { const p = this.policy(); return this.state.stage === "create" || (!!p && this.needsPreviewFor(p as UpdatePolicy)); }
  newestFirst() { return !!this.state.site || !!this.state.target?.open_at; }
  async preview() {
    const policy = this.policy(); if (!policy || ("remove_message_ids" in policy && policy.remove_message_ids?.length)) return;
    await this.run(async () => {
      this.invalidate();
      const p = await this.client.preview(policy, this.state.target?.share_id, this.newestFirst()); this.valid();
      this.prepared = { policy, fingerprint: JSON.stringify(policy) }; this.state.preview = p;
    });
  }
  async morePreview() {
    const base = this.state.preview; if (!base?.next_cursor) return;
    await this.run(async () => {
      const page = await this.client.previewPage(base.preview_id, base.next_cursor!, this.newestFirst()); this.valid();
      if (page.preview_id !== base.preview_id || page.policy_version !== base.policy_version || page.expires_at !== base.expires_at || page.requires_insecure_transport_ack !== base.requires_insecure_transport_ack || this.state.preview !== base) { this.invalidate(); throw new ShareError("revision_conflict"); }
      const messages = this.newestFirst() ? [...page.messages, ...base.messages] : [...base.messages, ...page.messages];
      if (new Set(messages.map((message) => message.message_id)).size !== messages.length) {
        this.invalidate(); throw new ShareError("revision_conflict");
      }
      this.state.preview = { ...base, ...page, messages };
    });
  }
  directCreate() {
    const { stage, site, preview, catalog } = this.state;
    return stage === "create" && !preview && !!site && site.http === catalog?.requires_insecure_transport_ack;
  }
  canSave() {
    if (this.state.busy || !this.client.valid() || !this.policy()) return false;
    if (!this.needsPreview()) return true;
    if ((this.state.site?.http || this.state.preview?.requires_insecure_transport_ack) && !this.state.transportAcknowledged) return false;
    return this.directCreate() || (this.state.acknowledged && this.previewValid());
  }
  async save() {
    if (!this.canSave()) return;
    const policy = this.policy()!; const p = this.state.preview;
    const transport = this.state.transportAcknowledged ? { insecure_transport: true as const } : undefined;
    const acknowledgement = this.needsPreview() && p ? { sensitive_content: true as const, policy_version: p.policy_version, preview_id: p.preview_id, ...transport } : transport;
    const create = this.state.stage === "create";
    await this.run(async () => {
      if (create) {
        try {
          const result = await this.client.create(policy as CreatePolicy, acknowledgement); this.valid();
          if (!active(result.share) || !validLink(result.public_url, this.state.site) || (result.public_url.startsWith("http:") && !acknowledgement?.insecure_transport)) throw new ShareError("invalid_response");
          this.state.publicURL = result.public_url; this.state.target = withoutLink(result.share); this.state.stage = "created"; this.invalidate();
        } catch (e) {
          this.invalidate();
          if (e instanceof ShareError && ["public_origin_unavailable", "revision_conflict", "owner_enrollment_required", "manager_owner_unbound", "empty_after_filter", "conversation_cleared", "conversation_archived", "not_owner", "scope_changed", "source_unsupported", "source_incomplete", "source_limit", "node_outdated", "machine_offline", "mesh_machine_unsupported", "manager_unsupported"].includes(e.code)) throw e;
          throw new ShareError("lost");
        }
      } else {
        const result = await this.client.update(this.state.target!.share_id, policy as UpdatePolicy, acknowledgement); this.valid();
        this.state.target = withoutLink(result.share); this.invalidate(); this.state.sealed = null; this.state.removed = []; this.state.replacing = false;
        this.state.includeFuture = result.share.include_future; this.state.showTools = this.client.targetKind === "assistant" ? false : result.share.show_tools; this.state.expiresAt = result.share.expires_at;
        const messages = await this.client.messages(result.share.share_id); this.valid();
        if (messages.revision !== result.share.revision || messages.content_version !== result.share.content_version) throw new ShareError("revision_conflict");
        this.state.sealed = messages;
      }
    });
  }
  async revoke() {
    const target = this.state.target; if (!target || target.status !== "active") return;
    await this.run(async () => {
      const result = await this.client.revoke(target.share_id, target.revision); this.valid();
      if (result.share_id !== target.share_id || result.status !== "revoked" || result.revision !== target.revision + 1) throw new ShareError("invalid_response");
      this.state.target = { ...target, status: "revoked", revision: result.revision }; this.state.sealed = null; this.state.publicURL = null; this.invalidate();
    });
  }
}

const PRIVATE_HOST_SUFFIXES = [".localhost", ".local", ".home.arpa", ".internal", ".lan", ".localdomain", ".invalid"];

function isPrivateIPv4(host: string): boolean {
  const parts = host.split(".");
  if (parts.length !== 4 || parts.some((p) => !/^\d+$/.test(p))) return false;
  const nums = parts.map(Number);
  if (nums.some((n) => n < 0 || n > 255)) return true;
  const [a, b] = nums;
  return a === 0
    || a === 10
    || (a === 100 && b >= 64 && b <= 127)
    || a === 127
    || (a === 169 && b === 254)
    || (a === 172 && b >= 16 && b <= 31)
    || (a === 192 && b === 168)
    || a >= 224;
}

function isPrivateIPv6(host: string): boolean {
  const ip = host.toLowerCase();
  if (ip === "::" || ip === "::1") return true;
  const mapped = /^::ffff:(\d+\.\d+\.\d+\.\d+)$/.exec(ip);
  if (mapped) return isPrivateIPv4(mapped[1]);
  const mappedHex = /^::ffff:([0-9a-f]{1,4}):([0-9a-f]{1,4})$/.exec(ip);
  if (mappedHex) {
    const hi = parseInt(mappedHex[1], 16);
    const lo = parseInt(mappedHex[2], 16);
    return isPrivateIPv4(`${hi >> 8}.${hi & 255}.${lo >> 8}.${lo & 255}`);
  }
  const first = ip.split(":")[0] || "0";
  const head = parseInt(first, 16);
  if (Number.isNaN(head)) return true;
  // Unique local fc00::/7, link-local fe80::/10, multicast ff00::/8.
  return (head & 0xfe00) === 0xfc00 || (head & 0xffc0) === 0xfe80 || (head & 0xff00) === 0xff00;
}

/** Returns the browser's current origin when it is reachable from the internet (e.g. behind a reverse proxy), else "". */
export function publicBrowserOrigin(raw?: string): string {
  const source = raw ?? (typeof location !== "undefined" ? location.origin : "");
  if (!source) return "";
  try {
    const url = new URL(source);
    if (!["http:", "https:"].includes(url.protocol) || url.username || url.password || !url.hostname) return "";
    const host = url.hostname.replace(/^\[|\]$/g, "").replace(/\.$/, "").toLowerCase();
    if (!host) return "";
    if (host.includes(":")) return isPrivateIPv6(host) ? "" : url.origin;
    if (/^\d+(?:\.\d+){3}$/.test(host)) return isPrivateIPv4(host) ? "" : url.origin;
    if (host === "localhost" || !host.includes(".") || host.startsWith(".") || host.includes("..")) return "";
    if (PRIVATE_HOST_SUFFIXES.some((suffix) => host.endsWith(suffix))) return "";
    return url.origin;
  } catch {
    return "";
  }
}
