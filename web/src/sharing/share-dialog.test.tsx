// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "../lib/api";
import { SharesClient } from "./client";
import { SharingModel } from "./model";
import type { Catalog, ShareMetadata } from "./types";

const origin = "https://hub.example.test";
const path = `/share/${"A".repeat(64)}`;
const response = (body: unknown) => Response.json(body);
const expires = () => new Date(Date.now() + 600_000).toISOString();
const catalog = (): Catalog => ({
  can_share: true, reason: null, can_include_future: true, complete: true,
  requires_insecure_transport_ack: false, snapshot_id: "snapshot", snapshot_version: "version",
  expires_at: expires(), messages: [], total_messages: 4,
});
const metadata = (patch: Partial<ShareMetadata> = {}): ShareMetadata => ({
  share_id: "published", revision: 1, content_version: 1, selection: { mode: "all", count: 4 },
  include_future: false, show_tools: false, created_at: new Date().toISOString(),
  updated_at: new Date().toISOString(), expires_at: expires(), status: "active",
  publication_status: "frozen", pause_reason: null, ...patch,
});
function setup(fetcher: typeof fetch) {
  vi.stubGlobal("fetch", fetcher);
  return new SharingModel(new SharesClient("manager", "machine", "session", () => true), () => {});
}
beforeEach(() => {
  vi.stubGlobal("location", new URL(origin));
  setToken("synthetic-device");
});
afterEach(() => { vi.unstubAllGlobals(); setToken(""); });

describe("sharing dialog", () => {
  it("loads the latest preview window on demand and prepends older messages before publishing", async () => {
    const calls: string[] = [];
    const expiry = expires();
    let created: Record<string, unknown> | undefined;
    const model = setup(async (url, init) => {
      const address = String(url);
      calls.push(address);
      if (address.includes("/share-catalog")) return response(catalog());
      if (address.endsWith("/sharing/site")) return response({ origin, ready: true, http: false });
      if (address.includes("share-preview")) {
        const older = address.includes("cursor=earlier");
        expect(address).toContain("order=desc");
        expect(address).toContain("limit=25");
        if (!older) expect(JSON.parse(String(init?.body))).not.toHaveProperty("open_at");
        return response({
          preview_id: "view", expires_at: expiry, policy_version: 1, selected_count: 2, omitted_count: 0,
          messages: [{ message_id: older ? "first" : "second", role: "assistant", text: "Reply" }],
          next_cursor: older ? null : "earlier",
        });
      }
      created = JSON.parse(String(init?.body));
      return response({ share: metadata({ open_at: "latest" }), public_url: origin + path });
    });
    await model.beginCreate();
    model.change({ openAt: "latest" });
    expect(calls.some((address) => address.includes("preview"))).toBe(false);
    await model.preview();
    expect(model.canSave()).toBe(false);
    await model.morePreview();
    expect(model.state.preview?.messages.map((message) => message.message_id)).toEqual(["first", "second"]);
    model.acknowledge(true);
    await model.save();
    expect(created).toMatchObject({ open_at: "latest", acknowledgement: { preview_id: "view", policy_version: 1 } });
    model.dispose();
  });

  it("can change just the opening position without widening a frozen selection", async () => {
    const model = setup(async (url) => response(String(url).includes("/messages")
      ? { messages: [], revision: 1, content_version: 1, next_cursor: null }
      : { share: metadata({ open_at: "start" }), can_widen: false, reason: "machine_offline" }));
    await model.edit("published");
    model.change({ openAt: "latest" });
    expect(model.policy()).toEqual({ expected_revision: 1, open_at: "latest" });
    expect(model.needsPreview()).toBe(false);
    expect(model.canSave()).toBe(true);
    model.dispose();
  });

  it.each([true, false])("rechecks existing links and only issues a legacy link on request (recoverable %s)", async (recoverable) => {
    const calls: string[] = [];
    const link = origin + path;
    const model = setup(async (url, init) => {
      const address = String(url);
      calls.push(`${init?.method} ${address.split("?")[0]}`);
      if (address.endsWith("/sharing/site")) return response({ origin, ready: true, http: false });
      if (address.endsWith("/published")) return response({ share: metadata({ public_url: link }) });
      if (address.endsWith("/link")) return response({ share: metadata(), public_url: link, preserved_previous: true });
      return response({ shares: [metadata(recoverable ? { public_url: link } : {})] });
    });
    await model.list();
    expect(calls).toHaveLength(1);
    expect(model.hasLink("published")).toBe(recoverable);
    expect(JSON.stringify(model.state)).not.toContain(link);
    await model.recoverLink("published");
    expect(calls.slice(1)).toEqual(["GET /api/v1/sharing/site", recoverable ? "GET /api/v1/agent-shares/published" : "POST /api/v1/agent-shares/published/link"]);
    expect(model.state.publicURL).toBe(link);
    model.dispose();
    expect(model.state.publicURL).toBeNull();
  });

  it.each([
    { status: "revoked" as const }, { expires_at: new Date(0).toISOString() }, { share_id: "different" },
    { public_url: `https://other.example.test${path}` }, { public_url: `${origin}${path}?extra=1` },
    { public_url: `https://user@hub.example.test${path}` }, { public_url: `${origin}${path}#fragment` },
  ])("never offers an invalid or stale capability %j", async (patch) => {
    const model = setup(async (url) => {
      if (String(url).endsWith("/sharing/site")) return response({ origin, ready: true, http: false });
      const share = metadata({ public_url: origin + path });
      return response(String(url).endsWith("/published") ? { share: { ...share, ...patch } } : { shares: [share] });
    });
    await model.list();
    await model.recoverLink("published");
    expect(model.state.publicURL).toBeNull();
    expect(model.state.error).toBe("share_link_unrecoverable");
    model.dispose();
  });

  it("creates only after a deliberate action on a verified public site", async () => {
    const writes: unknown[] = [];
    const model = setup(async (url, init) => {
      if (String(url).includes("/share-catalog")) return response(catalog());
      if (String(url).endsWith("/sharing/site")) return response({ origin, ready: true, http: false });
      writes.push(JSON.parse(String(init?.body)));
      return response({ share: metadata(), public_url: origin + path });
    });
    await model.beginCreate();
    expect(writes).toEqual([]);
    expect(model.canSave()).toBe(true);
    await model.save();
    expect(writes).toEqual([expect.objectContaining({
      snapshot_id: "snapshot", snapshot_version: "version", selection: { mode: "all" },
      include_future: false, show_tools: false, expires_in_days: 3,
    })]);
    expect(model.state.publicURL).toBe(origin + path);
    model.dispose();
  });

  it("requires fresh acknowledgement for direct HTTP creation", async () => {
    const address = "http://share.example.test";
    const model = setup(async (url, init) => {
      if (String(url).includes("/share-catalog")) return response({ ...catalog(), requires_insecure_transport_ack: true });
      if (String(url).endsWith("/sharing/site")) return response({ origin: address, ready: true, http: true });
      expect(JSON.parse(String(init?.body)).acknowledgement).toEqual({ insecure_transport: true });
      return response({ share: metadata(), public_url: address + path });
    });
    await model.beginCreate();
    expect(model.canSave()).toBe(false);
    model.acknowledgeTransport(true);
    expect(model.canSave()).toBe(true);
    model.change({ days: 7 });
    expect(model.canSave()).toBe(false);
    model.acknowledgeTransport(true);
    await model.save();
    expect(model.state.publicURL).toBe(address + path);
    model.dispose();
  });

  it("keeps an unconfigured site closed", async () => {
    const model = setup(async (url) => response(String(url).includes("/share-catalog") ? catalog() : { origin: "", ready: false }));
    await model.beginCreate();
    expect(model.state.error).toBe("public_origin_unavailable");
    expect(model.canSave()).toBe(false);
    model.dispose();
  });

  it("does not claim a candidate on read or publish it after confirmation", async () => {
    const writes: unknown[] = [];
    const model = setup(async (url, init) => {
      if (String(url).endsWith("/sharing/site")) return response({ origin, ready: true, http: false });
      if (init?.method === "POST") {
        expect(String(url)).toMatch(/\/ownership-claim$/);
        writes.push(JSON.parse(String(init.body)));
      }
      return response(writes.length ? catalog() : { can_share: false, can_claim: true, reason: "ownership_unbound" });
    });
    await model.beginCreate();
    expect(model.canSave()).toBe(false);
    expect(writes).toEqual([]);
    await model.claimDirect();
    expect(writes).toEqual([{ confirmed: true }]);
    expect(model.state.stage).toBe("create");
    expect(model.state.publicURL).toBeNull();
    model.dispose();
  });
});
