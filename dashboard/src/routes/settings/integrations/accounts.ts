/**
 * What a disconnect does to the accounts that a module's program made for the
 * agents. A disconnect is every agent turned off, by the same steps, so the
 * engine is asked for the plan of that draft (a dry run, which writes nothing)
 * and the steps are said in the module's own words: one app suspends an
 * account, another deletes it, and no sentence of ours is true of both.
 */

import { useEffect, useState } from "react";
import { accessApi, type AccessDraft } from "~/lib/seatAccess/api.ts";
import type { AccessOtherUse } from "~/contract/access.ts";
import { asSentence } from "~/lib/format.ts";
import { lanesOf, withEnabled } from "./access/logic.ts";

/** The accounts that are also for the same other apps, by the names of those. */
export interface SharedAccounts {
  who: string[];
  at: string[];
  /** Nobody could read whether they are. */
  unread: boolean;
}

export interface AccountsThere {
  /** Crewlet made at least one account that is still there, on or off. */
  made: boolean;
  /**
   * The agents whose account there is for this app alone, each with what the app calls it where
   * that is known. Undefined where the accounts could not be read.
   */
  who?: string[];
  /** The agents whose account is another app's too, or, where that could not be read, may be. */
  shared?: SharedAccounts[];
  /**
   * What becomes of each agent that is on: the agents the same steps are for,
   * and the steps. Undefined where the engine could not say.
   */
  off?: { who: string[]; steps: string }[];
}

/**
 * The other apps that an account is for, or undefined for one that is this app's alone. ONE IT IS
 * KNOWN TO BE FOR SETTLES IT: the account is kept, whatever could not be read of the rest.
 */
function otherApps(uses: readonly AccessOtherUse[]): Omit<SharedAccounts, "who"> | undefined {
  if (uses.length === 0) return undefined;
  const known = uses.filter((use) => !use.unread);
  const unread = known.length === 0;
  return { at: (unread ? uses : known).map((use) => use.name), unread };
}

/** `planned` is whether what becomes of each is asked too: not once nothing is done there. */
export async function accountsThere(kind: string, planned = true): Promise<AccountsThere> {
  const answer = await accessApi.read(kind);
  let draft: AccessDraft = {};
  const who: string[] = [];
  const shared = new Map<string, SharedAccounts>();
  for (const lane of lanesOf(answer))
    for (const seat of answer.seats) {
      const at = seat.lanes[lane.key];
      if (!at) continue;
      if (at.observed.exists && !lane.signed_in) {
        const named = at.observed.account ? `${seat.name} (${at.observed.account})` : seat.name;
        const other = otherApps(at.also_at ?? []);
        if (other) {
          const key = JSON.stringify(other);
          const same = shared.get(key) ?? { who: [], ...other };
          shared.set(key, { ...same, who: [...same.who, named] });
        } else who.push(named);
      }
      if (at.desired.enabled && !seat.departed) draft = withEnabled(draft, seat, lane, false);
    }
  const there = {
    made: who.length + shared.size > 0,
    who,
    ...(shared.size > 0 && { shared: [...shared.values()] }),
  };
  if (!planned) return there;
  if (Object.keys(draft).length === 0) return { ...there, off: [] };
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
    return { ...there, off: [...off].map(([steps, of]) => ({ who: of, steps })) };
  } catch {
    return there; // the question has its own words for a plan nobody has
  }
}

/**
 * [accountsThere] of the connection named, "reading" until it is known. One that
 * could not be read is taken to have accounts: not knowing is no reason to keep
 * from anybody that they can be removed, which only this disconnect can do.
 */
export function useAccountsThere(
  kind: string | undefined,
  planned = true,
): AccountsThere | "reading" | undefined {
  const [there, setThere] = useState<AccountsThere>();
  useEffect(() => {
    if (!kind) return;
    let live = true;
    accountsThere(kind, planned).then(
      (is) => live && setThere(is),
      () => live && setThere({ made: true }),
    );
    return () => {
      live = false;
    };
  }, [kind, planned]);
  return kind ? (there ?? "reading") : undefined;
}
