export interface Nav { route: string; param?: string }

/** Accepts /w/<route>, /w/tree/<nodeId>, /w/pools, with or without leading "#" or "#/". */
export function parseNav(pathOrHash: string): Nav {
  let s = pathOrHash.replace(/^#/, "").split("?")[0];
  const i = s.indexOf("/w/");
  if (i >= 0) s = s.slice(i + 3);
  else s = s.replace(/^\/+/, "");
  const parts = s.split("/").filter(Boolean).map((p) => { try { return decodeURIComponent(p); } catch { return p; } });
  if (!parts.length) return { route: "home" };
  return parts.length > 1 ? { route: parts[0], param: parts.slice(1).join("/") } : { route: parts[0] };
}

export function formatNav(n: Nav): string {
  return `#/w/${encodeURIComponent(n.route)}${n.param ? "/" + n.param.split("/").map(encodeURIComponent).join("/") : ""}`;
}

/** Map a route to the tab that owns it (tab.route === route.. or route has the tab's route as head). */
export function routeForTab(tabs: { id: string; route: string }[], nav: Nav): string | undefined {
  return tabs.find((t) => t.route === nav.route)?.id;
}
