// Every computer's load now and where to put new work (#29570): GET /api/v1/assistant/machine-resources, the hub's
// read-only view of the same samples the computers' cards draw, with its placement recommendations (docs/server/
// launcher-health.md, "machine-resources … recommendations"): the eligible computers ranked best first, then the ones it
// would not put work on, each with a summary and its reasons in the user's language. The page only draws them.
import { useEffect, useState } from "react";
import { api, ApiError } from "./api";
import { documentPage, latestRequest, visiblePoll } from "./visible-poll";

/** One computer's load as the hub last read it; a value the hub could not vouch for is null. */
export interface MachineResource {
  id: string;
  name: string;
  /** online | offline | unresponsive … */
  state: string;
  online: boolean;
  cores: number | null;
  cpu_busy_percent: number | null;
  load_1m: number | null;
  memory_available_bytes: number | null;
  memory_total_bytes: number | null;
  working_agents: number | null;
  is_hub: boolean;
}

/** Why the hub would not put work on a computer now, in the user's language. */
export interface PlacementExclusion {
  key: string;
  reason: string;
}

/** One computer's place in the hub's ranking: eligible ones carry their rank (1 first), the others their reasons. */
export interface PlacementRecommendation {
  machine_id: string;
  name: string;
  eligible: boolean;
  rank?: number;
  is_hub?: boolean;
  summary: string;
  headroom?: { working_agents?: number; load_per_core?: number; memory_available_bytes?: number; memory_total_bytes?: number } | null;
  exclusions?: PlacementExclusion[];
}

export interface MachineResources {
  machines: MachineResource[];
  recommendations?: PlacementRecommendation[];
}

/** The hub's answer, read now and every 30 s while the page is in front; null until it comes and from a hub without
 *  the route (404, asked no more). */
export function useMachineResources(): MachineResources | null {
  const [answer, setAnswer] = useState<MachineResources | null>(null);
  useEffect(() => {
    let gone = false;
    const request = latestRequest<MachineResources>(
      (response) => setAnswer(Array.isArray(response?.machines) ? response : null),
      (error) => {
        if (error instanceof ApiError && error.status === 404) gone = true;
        setAnswer(null);
      },
    );
    const read = () => gone ? Promise.resolve() : request.run(() => api<MachineResources>("/assistant/machine-resources"));
    const stop = visiblePoll(read, 30_000, documentPage);
    return () => {
      request.dispose();
      stop();
    };
  }, []);
  return answer;
}
