import { describe, expect, it } from "vitest";
// the feature modules (the health page is one: docs/web/web.md "Modules")
import { MODULES } from "../modules";
import { parse, routePath, showsSession } from "./router";
// the health module, when this run has it (the core-only lane, #13932, runs with no module)
const HEALTH = MODULES.some((m) => m.id === "health");
const PROJECTS = MODULES.some((m) => m.id === "projects");

it.each(["", "view=list&", "view=board&", "view=calendar&mode=week&date=2026-12-09&", "direction=work&"])(
  "retains a saved to-do address without an item for %s", (query) => {
    const search = `?${query}manager=other%2Bteam`;
    const route = parse("/todos", search);
    expect(route).toMatchObject({ name: "todos", manager: "other+team" });
    expect(routePath(route)).toBe(`/todos${search}`);
  },
);

it("keeps the personal checklist separate and gives a linked item priority over a direction", () => {
  expect(parse("/todos", "?view=personal&manager=work")).toEqual({ name: "todos", view: "personal" });
  expect(parse("/todos/item", "?direction=dir&id=other&manager=work")).toEqual({ name: "todos", id: "item", manager: "work" });
});

describe("showsSession", () => {
  it("knows an agent's chat by its own address and by its tab's (#3405)", () => {
    expect(showsSession(parse("/s/mac/s1"), "mac", "s1")).toBe(true);
    expect(showsSession(parse("/t/mac/space/slot/s1"), "mac", "s1")).toBe(true);
    expect(showsSession(parse("/s/mac/s2"), "mac", "s1")).toBe(false);
    expect(showsSession(parse("/t/other/space/slot/s1"), "mac", "s1")).toBe(false);
    expect(showsSession(parse("/t/mac/space/slot"), "mac", "s1")).toBe(false);
    expect(showsSession(parse("/todos"), "mac", "s1")).toBe(false);
  });
});

it("opens a request by its own id without inventing a session", () => {
  expect(parse("/requests/request-one")).toEqual({ name: "request", id: "request-one" });
  expect(showsSession(parse("/requests/request-one"), "example-computer", "")).toBe(false);
});

describe("a Persona chat opened at a message (#6283)", () => {
  it("reads ?at= and writes it back", async () => {
    const { href } = await import("./router");
    const r = parse("/persona/c1", "?machine=server&at=i1%230");
    expect(r).toEqual({ name: "persona", sid: "c1", mid: "server", at: "i1#0" });
    expect(href(r)).toBe("/persona/c1?machine=server&at=i1%230");
    expect(parse("/persona/c1", "")).toEqual({ name: "persona", sid: "c1" });
  });
});

describe("an address that is no page (web usability audit item 42)", () => {
  it("is not found, keeping the address as it came, instead of Overview", async () => {
    const { routePath } = await import("./router");
    expect(parse("/foo-bar-unknown")).toEqual({ name: "not-found", path: "/foo-bar-unknown" });
    expect(parse("/foo", "?x=1")).toEqual({ name: "not-found", path: "/foo?x=1" });
    expect(parse("/foo", "x=1")).toEqual({ name: "not-found", path: "/foo?x=1" });
    // a link missing the part that names the thing
    for (const path of ["/s/mac", "/t/mac/space", "/requests", "/space/mac", "/extension/x"]) expect(parse(path).name).toBe("not-found");
    expect(routePath(parse("/foo-bar-unknown"))).toBe("/foo-bar-unknown");
  });

  it("leaves every page's own address alone", () => {
    expect(parse("/")).toEqual({ name: "persona" });
    expect(parse("/overview")).toEqual({ name: "home" });
    for (const path of ["/inbox", "/inbox/nope", "/messages", "/messages/oc_1", ...(PROJECTS ? ["/projects", "/project/demo", "/projects/unsorted"] : []), "/kb", "/kb/x/y", "/todos", "/settings", "/machines", "/machines/nope", "/a", "/a/nope", "/agents", "/agents/archived", "/history", ...(HEALTH ? ["/health"] : []), "/routines", "/assistant", "/terminal", "/subscriptions", "/workspace-board", "/plugin/x/y", "/persona/new"]) {
      expect(parse(path).name, path).not.toBe("not-found");
    }
  });
});

describe("the core's addresses (core/module-host.ts CORE_PATHS)", () => {
  it("lists every first segment parse routes, so no module can take one", async () => {
    const { readFileSync } = await import("node:fs");
    const { CORE_PATHS } = await import("../core/module-host");
    const source = readFileSync(new URL("./router.ts", import.meta.url), "utf8");
    const parse = source.slice(source.indexOf("export function parse("), source.indexOf("export function routeAt("));
    const segments = [...parse.matchAll(/p\[0\] === "([^"]+)"/g)].map((m) => m[1]!);
    expect(segments.length).toBeGreaterThan(20);
    expect(segments.filter((x) => !CORE_PATHS.has(x))).toEqual([]);
    for (const x of ["persona", "j"]) expect(CORE_PATHS.has(x)).toBe(true); // assistantPath
  });

  it("lists nothing parse does not route, but what the hub serves beside the app", async () => {
    const { readFileSync } = await import("node:fs");
    const { CORE_PATHS } = await import("../core/module-host");
    const source = readFileSync(new URL("./router.ts", import.meta.url), "utf8");
    const parse = source.slice(source.indexOf("export function parse("), source.indexOf("export function routeAt("));
    const segments = new Set([...parse.matchAll(/p\[0\] === "([^"]+)"/g)].map((m) => m[1]!));
    // assistantPath's segments, and the hub's own addresses next to the app's (its API, sign-in, shared pages, the admin
    // UI, static files). The live screen's /screen is the screen-share module's page of its own (standalonePages).
    const beside = new Set(["persona", "j", "api", "login", "share", "admin", "assets"]);
    expect([...CORE_PATHS].filter((x) => !segments.has(x) && !beside.has(x))).toEqual([]);
  });
});

describe("the Terminal page's address (/shell)", () => {
  it("names a computer and one of its shells, or neither, and spells it back the same way", () => {
    expect(parse("/shell")).toEqual({ name: "shell" });
    expect(parse("/shell/mac")).toEqual({ name: "shell", mid: "mac" });
    expect(parse("/shell/mac/pane%3Aw9%3Ap1")).toEqual({ name: "shell", mid: "mac", id: "pane:w9:p1" });
    for (const path of ["/shell", "/shell/mac", "/shell/mac/pane%3Aw9%3Ap1"]) expect(routePath(parse(path))).toBe(path);
    expect(routePath({ name: "shell", mid: "my mac", id: "pane:w9:p1" })).toBe("/shell/my%20mac/pane%3Aw9%3Ap1");
    // a shell without its computer names nothing: the page itself
    expect(routePath({ name: "shell", id: "pane:w9:p1" })).toBe("/shell");
  });
});
