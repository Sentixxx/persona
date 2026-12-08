import { useEffect, useState, useSyncExternalStore } from "react";
import { api, credentialOwner, subscribeCredentialOwner } from "./api";
import { MANAGER_HEADER, useShownManager } from "./manager-choice";

export async function hasFullDeviceAccess(manager: string, signal: AbortSignal): Promise<boolean> {
  // The route itself is full-device-only. An empty current id is a full hub credential.
  const result = await api<{ tokens: { id: string; role?: string }[]; current: string }>("/auth/tokens", {
    signal, headers: { [MANAGER_HEADER]: manager },
  });
  return Array.isArray(result.tokens) && typeof result.current === "string"
    && (result.current === "" || result.tokens.some((token) => token.id === result.current && token.role === "full"));
}

export function useFullDeviceAccess(enabled: boolean): boolean {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const manager = useShownManager();
  const [access, setAccess] = useState<{ owner: string; manager: string }>();
  useEffect(() => {
    if (!enabled) return;
    const controller = new AbortController();
    void hasFullDeviceAccess(manager, controller.signal).then((full) => {
      if (!controller.signal.aborted) setAccess(full ? { owner, manager } : undefined);
    }, () => { if (!controller.signal.aborted) setAccess(undefined); });
    return () => controller.abort();
  }, [enabled, owner, manager]);
  return enabled && access?.owner === owner && access.manager === manager;
}
