/**
 * A KEY SAVED BY THE PLAN, from the step that takes it: the key a browser step
 * downloaded for an agent's identity, saved through that identity sheet's own
 * save (`lib/seatAccess/identitySave.ts`: the same hand-in rule, the same
 * route, the same verdict), with no sheet opened over the drawer.
 *
 * THE PLAN'S RUNNER SAVES IT, on the person's Let Ask Crewlet do it or their
 * own press on the step (ADR-0186): the model has no tool, field or route that
 * reaches it, and the identity route is a verb Ask Crewlet never takes. A step-up the
 * engine asks for is the application's own dialog, which says who asked. The
 * key is saved to the agent and the lane the engine's binding names, never
 * the first lane that happens to take a file.
 */

import type { AssistantPlanBrowserIdentity } from "~/contract/assistant.ts";
import { fileSaved, holds, readFile, type HandedFile } from "~/lib/desktop/handoff.ts";
import { accessApi, refusalWords } from "~/lib/seatAccess/api.ts";
import { broughtFromFile, saveIdentity } from "~/lib/seatAccess/identitySave.ts";
import { RestError } from "~/protocol/rest.ts";

/** What saving the key came to: saved and checked, or why not, in the person's words. */
export type KeySaved = { saved: true } | { saved: false; said: string };

/** Where the person finishes a key the plan could not save: the identity sheet, walked through. */
const FINISH = "Walk me through it opens the agent's identity, to finish it there.";

/** The step-up dialog's line naming who asked for the save. */
export function requestedBy(identity: AssistantPlanBrowserIdentity): string {
  return `Requested by Ask Crewlet to save the ${identity.lane_name} key for ${identity.agent}`;
}

/**
 * Save the key the app holds for `identity`'s step, as that agent's identity
 * at that lane. `saved` runs once it is saved, before the file is let go, so
 * the step never reads as holding no key in between.
 */
export async function saveHeldKey(
  file: HandedFile,
  identity: AssistantPlanBrowserIdentity,
  saved: () => void,
): Promise<KeySaved> {
  try {
    const text = await readFile(file);
    if (text === null) {
      return {
        saved: false,
        said: "The Crewlet app no longer holds the file, so choose Walk me through it to finish on the agent's identity.",
      };
    }
    const answer = await accessApi.read(file.kind);
    const seat = answer.seats.find((s) => s.handle === identity.seat);
    const guide = seat?.lanes[identity.lane as keyof typeof seat.lanes]?.identity?.guide;
    if (!seat || guide?.back.kind !== "file") {
      return {
        saved: false,
        said: `${identity.agent} has no ${identity.lane_name} identity here that takes a file now.`,
      };
    }
    const brought = broughtFromFile(guide.back, guide.vendor, new File([text], file.name));
    if (!brought.ok) return { saved: false, said: `${brought.message} ${FINISH}` };
    // A PLAN STOPPED OR WALKED THROUGH MEANWHILE let the key go: nothing is saved.
    if (!holds(file))
      return { saved: false, said: "The plan let go of the key, so it was not saved." };
    const { verdict } = await saveIdentity(
      { kind: file.kind, seat, lane: identity.lane },
      brought.brought,
      { stepUpRequestedBy: requestedBy(identity) },
    );
    if (verdict.outcome !== "works") return { saved: false, said: verdict.summary };
    saved();
    fileSaved(file);
    return { saved: true };
  } catch (err) {
    // A CONFIRMATION CLOSED UNANSWERED is the person's no: nothing was saved.
    // Only the engine's step-up is ever asked ([RestError.unanswered]): a
    // gateway's JSON naming the code is said as who answered.
    return {
      saved: false,
      said:
        err instanceof RestError && !err.unanswered && err.code === "step_up_required"
          ? "You did not confirm it’s you, so the key was not saved."
          : refusalWords(err),
    };
  }
}
