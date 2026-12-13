import { BASE } from "./base";
import type { PersonaInfo, PersonaManifest, PersonaState } from "./persona";

export function avatarFile(manifest: PersonaManifest, px: number, dark = false): string | undefined {
  const variant = dark ? manifest.avatar?.dark : undefined;
  const darkSizes = variant?.sizes && Object.keys(variant.sizes).length ? variant.sizes : undefined;
  if (variant?.svg) return variant.svg;
  if (!darkSizes && manifest.avatar?.svg) return manifest.avatar.svg;
  const sizes = Object.entries(darkSizes ?? manifest.avatar?.sizes ?? {})
    .map(([width, file]) => [Number(width), file] as const)
    .filter(([width]) => Number.isFinite(width))
    .sort(([left], [right]) => left - right);
  return (sizes.find(([width]) => width >= px) ?? sizes[sizes.length - 1])?.[1];
}

export function dotFile(manifest: PersonaManifest, state: PersonaState): string | undefined {
  return (manifest.dot?.states?.[state] ?? manifest.dot?.states?.idle)?.file;
}

export function personaFileURL(persona: Pick<PersonaInfo, "id" | "rev">, file: string, _token?: string): string {
  const path = file.split("/").map(encodeURIComponent).join("/");
  return `${BASE}/api/v1/personas/${encodeURIComponent(persona.id)}/${path}?rev=${encodeURIComponent(persona.rev)}`;
}
