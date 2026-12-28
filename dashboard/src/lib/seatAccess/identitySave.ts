/**
 * AN AGENT'S IDENTITY SAVED: what a person brought back from the vendor (a
 * token) or asked Crewlet to make, sent to the seat's identity route, and
 * answered as the engine's verdict and the tab as it now stands.
 */

import type { AgentIdentityBrought } from "@crewlethq/ui";
import type { AccessAnswer, AccessSeat } from "~/contract/access.ts";
import type { SetupVerdict } from "~/contract/setup.ts";
import { accessApi, type IdentityRequest } from "./api.ts";

/** What a sheet's check sends: made by Crewlet, or the token a person brought. */
export function identityRequest(brought: AgentIdentityBrought): IdentityRequest {
  if (brought.made) return { way: "made" };
  return { way: "handed_in", value: brought.token };
}

/** Where an identity is saved: the integration, the agent, and its product's lane. */
export interface IdentityAt {
  kind: string;
  seat: AccessSeat;
  lane: string;
}

/** Save what was brought as `at`'s identity, and answer the engine's verdict and the tab as it now stands. */
export async function saveIdentity(
  at: IdentityAt,
  brought: AgentIdentityBrought,
): Promise<{ verdict: SetupVerdict; access: AccessAnswer }> {
  return accessApi.identity(at.kind, at.seat.handle, at.lane, identityRequest(brought));
}
