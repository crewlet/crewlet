/**
 * AN AGENT'S IDENTITY SAVED, THE ONE WAY. What a person brought back from the
 * vendor (a key file, a token) or asked Crewlet to make is held to the kit's
 * hand-in rule (`agentIdentityBrought`), sent to the seat's credential route
 * (a credential the lane seals, Expo's robot token) or its identity route, and
 * answered as the engine's verdict and the tab as it now stands. The identity
 * sheet's Check and a plan step's Save the key both save through here, so the
 * two can never check, require or send differently.
 *
 * A STEP-UP IS THE TRANSPORT'S: a request the engine refuses for a fresh proof
 * of identity is confirmed and replayed (`protocol/rest.ts`), by the
 * application's dialog unless the caller confirms inline (`confirmStepUp`).
 */

import {
  agentIdentityBrought,
  type AgentIdentityBroughtResult,
  type AgentIdentityHandIn,
  type AgentIdentityBrought,
} from "@crewlethq/ui";
import type { ReactNode } from "react";
import type { AccessAnswer, AccessGuideBack, AccessSeat } from "~/contract/access.ts";
import type { VendorTextPart } from "~/contract/vendortext.ts";
import type { SetupVerdict } from "~/contract/setup.ts";
import type { StepUpConfirmer } from "~/protocol/index.ts";
import { fileSaved, letGo, type HandedFile } from "~/lib/desktop/handoff.ts";
import { accessApi, type IdentityRequest } from "./api.ts";

/** A key ID in a file's name, as Apple names a key (`AuthKey_<ID>.p8`, `name (2).p8` once taken). */
export const ID_IN_FILE_NAME = /_([A-Z0-9]{6,})(?: \(\d+\))?\.[A-Za-z0-9]+$/;

/**
 * What the engine's hand-in asks for, as the kit's sheet takes it; `words`
 * draws the engine's hints (the sheet's vendor words), and a surface that
 * only checks what was brought draws none.
 */
export function handInOf(
  back: AccessGuideBack,
  words: (text: VendorTextPart[] | undefined) => ReactNode = () => null,
): AgentIdentityHandIn {
  switch (back.kind) {
    case "file":
      return {
        kind: "file",
        accept: back.accept ?? "",
        hint: words(back.hint),
        ...(back.label ? { field: { label: back.label, fromName: ID_IN_FILE_NAME } } : {}),
        // DIGITS ONLY TODAY (Apple's vendor number), so a phone offers its number pad.
        ...(back.detail
          ? { detail: { label: back.detail.label, hint: back.detail.hint, inputMode: "numeric" } }
          : {}),
      };
    case "token":
      return {
        kind: "token",
        label: back.label ?? "Token",
        hint: back.hint ? words(back.hint) : undefined,
      };
    default:
      return { kind: "nothing", text: words(back.text) };
  }
}

/** What a sheet's check sends: made by Crewlet, a file, a token, or an identity added at the product. */
export async function identityRequest(brought: AgentIdentityBrought): Promise<IdentityRequest> {
  if (brought.made) return { way: "made" };
  if (brought.file) {
    return {
      way: "handed_in",
      value: await brought.file.text(),
      file_name: brought.file.name,
      ...(brought.field ? { id: brought.field } : {}),
      ...(brought.detail ? { detail: brought.detail } : {}),
    };
  }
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
  options: { confirmStepUp?: StepUpConfirmer } = {},
): Promise<{ verdict: SetupVerdict; access: AccessAnswer }> {
  const body = await identityRequest(brought);
  const saved = at.seat.lanes[at.lane as keyof AccessSeat["lanes"]];
  return saved?.hand_in && body.value !== undefined
    ? accessApi.credential(at.kind, at.seat.handle, at.lane, body.value, options)
    : accessApi.identity(at.kind, at.seat.handle, at.lane, body, options);
}

/**
 * A file the desktop app handed over, once its save is decided: saved as
 * handed, the app drops its copy; saved with another file, or let go, the app
 * keeps it until its hold ends.
 */
export function settleHanded(
  held: HandedFile,
  savedAs: File | undefined,
  handed: File,
  ok: boolean,
): void {
  if (!ok) return;
  if (savedAs === handed) fileSaved(held);
  else letGo(held);
}

/** What a key file the app holds makes under `back`'s hand-in, as the sheet's Check would take it. */
export function broughtFromFile(
  back: AccessGuideBack,
  vendor: string,
  file: File,
): AgentIdentityBroughtResult {
  return agentIdentityBrought(handInOf(back), vendor, { file });
}
