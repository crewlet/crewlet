/**
 * What a disconnect does to the accounts that a module's program made for the
 * agents. A disconnect is every agent turned off, by the same steps, so the
 * engine is asked for the plan of that draft (a dry run, which writes nothing)
 * and the steps are said in the module's own words: one app suspends an
 * account, another deletes it, and no sentence of ours is true of both.
 */

import { useEffect, useState } from "react";
import { accessApi, type AccessDraft } from "~/lib/seatAccess/api.ts";
import { asSentence } from "~/lib/format.ts";
import { lanesOf, withEnabled } from "./access/logic.ts";

export interface AccountsThere {
  /** Crewlet made at least one account that is still there, on or off. */
  made: boolean;
  /**
   * What becomes of each agent that is on: the agents the same steps are for,
   * and the steps. Undefined where the engine could not say.
   */
  off?: { who: string[]; steps: string }[];
}

export async function accountsThere(kind: string): Promise<AccountsThere> {
  const answer = await accessApi.read(kind);
  let draft: AccessDraft = {};
  let made = false;
  for (const lane of lanesOf(answer))
    for (const seat of answer.seats) {
      const at = seat.lanes[lane.key];
      if (!at) continue;
      if (at.observed.exists && !lane.signed_in) made = true;
      if (at.desired.enabled && !seat.departed) draft = withEnabled(draft, seat, lane, false);
    }
  if (Object.keys(draft).length === 0) return { made, off: [] };
  try {
    const plan = await accessApi.plan(kind, draft);
    const off = new Map<string, string[]>();
    for (const { handle, steps } of plan.plans) {
      if (steps.length === 0) continue;
      const said = steps
        .flatMap((s) => [s.text, s.note ?? ""])
        .filter(Boolean)
        .map(asSentence)
        .join(" ");
      const name = answer.seats.find((s) => s.handle === handle)?.name ?? handle;
      off.set(said, [...(off.get(said) ?? []), name]);
    }
    return { made, off: [...off].map(([steps, who]) => ({ who, steps })) };
  } catch {
    return { made }; // the question has its own words for a plan nobody has
  }
}

/**
 * [accountsThere] of the connection named, "reading" until it is known. One that
 * could not be read is taken to have accounts: not knowing is no reason to keep
 * from anybody that they can be removed, which only this disconnect can do.
 */
export function useAccountsThere(kind: string | undefined): AccountsThere | "reading" | undefined {
  const [there, setThere] = useState<AccountsThere>();
  useEffect(() => {
    if (!kind) return;
    let live = true;
    accountsThere(kind).then(
      (is) => live && setThere(is),
      () => live && setThere({ made: true }),
    );
    return () => {
      live = false;
    };
  }, [kind]);
  return kind ? (there ?? "reading") : undefined;
}
