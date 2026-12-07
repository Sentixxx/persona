// Pure helpers over a scope's roles: the reporting tree the panel draws and the choices the form offers.
import type { RoleRecord } from "./api";

export interface RoleRow {
  record: RoleRecord;
  depth: number;
}

export interface RoleLayout {
  /** Roles in the reporting tree, parents before their subordinates, indented by depth. */
  tree: RoleRow[];
  /** Roles with no reporting target at all. */
  unattached: RoleRecord[];
}

const byName = (a: RoleRecord, b: RoleRecord) => a.spec.name.localeCompare(b.spec.name) || a.spec.slug.localeCompare(b.spec.slug);

/** Active roles only: an archived role is retired and no longer part of the organisation. */
export function liveRoles(records: readonly RoleRecord[]): RoleRecord[] {
  return records.filter((r) => r.spec.status !== "archived");
}

/** Lays the roles out along their `reports_to` links. A root is a role whose target is not a role of this scope (an
 *  anchor such as the project); a role with no target at all is unattached. A cycle never loops: each role is drawn once. */
export function layoutRoles(records: readonly RoleRecord[]): RoleLayout {
  const roles = liveRoles(records);
  const ids = new Set(roles.map((r) => r.id));
  const children = new Map<string, RoleRecord[]>();
  const roots: RoleRecord[] = [];
  const unattached: RoleRecord[] = [];
  for (const r of roles) {
    const target = r.spec.reports_to ?? "";
    if (target && ids.has(target) && target !== r.id) children.set(target, [...(children.get(target) ?? []), r]);
    else if (target) roots.push(r);
    else unattached.push(r);
  }
  const rank = (r: RoleRecord) => (r.spec.locked_root ? 0 : 1);
  roots.sort((a, b) => rank(a) - rank(b) || byName(a, b));
  const tree: RoleRow[] = [];
  const seen = new Set<string>();
  const walk = (r: RoleRecord, depth: number) => {
    if (seen.has(r.id)) return;
    seen.add(r.id);
    tree.push({ record: r, depth });
    for (const c of (children.get(r.id) ?? []).sort(byName)) walk(c, depth + 1);
  };
  for (const r of roots) walk(r, 0);
  // Members of a reporting cycle have no root above them: show them as unattached rather than dropping them.
  for (const r of roles) if (!seen.has(r.id) && !unattached.includes(r)) unattached.push(r);
  unattached.sort(byName);
  return { tree, unattached };
}

/** The roles a role may report to: active roles of the scope other than itself and its own subordinates. */
export function reportsToChoices(records: readonly RoleRecord[], self?: RoleRecord): RoleRecord[] {
  const roles = liveRoles(records);
  if (!self) return [...roles].sort(byName);
  const below = new Set<string>([self.id]);
  for (let grew = true; grew; ) {
    grew = false;
    for (const r of roles) {
      if (!below.has(r.id) && r.spec.reports_to && below.has(r.spec.reports_to)) {
        below.add(r.id);
        grew = true;
      }
    }
  }
  return roles.filter((r) => !below.has(r.id)).sort(byName);
}

const SLUG_RE = /^[a-z][a-z0-9_.-]{0,63}$/;

/** Whether a role slug matches the hub's name grammar (a lowercase letter first, then letters, digits, `_`, `.`, `-`). */
export function isValidRoleSlug(raw: string): boolean {
  return SLUG_RE.test(raw);
}

/** Derives a role slug from its display name; a name with no ASCII letters falls back to "role". */
export function slugifyRoleName(name: string, taken: ReadonlySet<string> = new Set()): string {
  let base = name
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9]+/g, "-")
    .replace(/^-+|-+$/g, "")
    .slice(0, 48)
    .replace(/-+$/, "");
  if (!/^[a-z]/.test(base)) base = base ? `role-${base}` : "role";
  if (!taken.has(base)) return base;
  for (let n = 2; n < 1000; n++) if (!taken.has(`${base}-${n}`)) return `${base}-${n}`;
  return `${base}-${Date.now().toString(36)}`;
}
