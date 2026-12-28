/**
 * AN AGENT'S IDENTITY SAVED: what a person brought back from the vendor (a
 * token) or asked Crewlet to make, sent to the seat's identity route, and
 * answered as the engine's verdict and the tab as it now stands.
 */

import type { AgentIdentityBrought, AgentIdentityHandIn } from "@crewlethq/ui";
import type { ReactNode } from "react";
import type { AccessAnswer, AccessGuideBack, AccessSeat } from "~/contract/access.ts";
import type { VendorTextPart } from "~/contract/vendortext.ts";
import type { SetupVerdict } from "~/contract/setup.ts";
import { accessApi, type IdentityRequest } from "./api.ts";

/**
 * What the engine's hand-in asks for, as the kit's sheet takes it; `words`
 * draws the engine's hints.
 */
export function handInOf(
  back: AccessGuideBack,
  words: (text: VendorTextPart[] | undefined) => ReactNode,
): AgentIdentityHandIn {
  if (back.kind === "token") {
    return {
      kind: "token",
      label: back.label ?? "Token",
      hint: back.hint ? words(back.hint) : undefined,
    };
  }
  return { kind: "nothing", text: words(back.text) };
}

/** What a sheet's check sends: made by Crewlet, a token, or an identity added at the product. */
export function identityRequest(brought: AgentIdentityBrought): IdentityRequest {
  if (brought.made) return { way: "made" };
  if (brought.token) return { way: "handed_in", value: brought.token };
  return { way: "invited" };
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
