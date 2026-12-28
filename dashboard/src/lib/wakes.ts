/**
 * What woke a turn, in words, and who can change how often it happens: the
 * turn ledger's wake reasons (`types.WakeOf` in the engine), `kind:reason`.
 */

import type { WakeKind } from "~/contract/spend.ts";
import { PHRASES } from "~/contract/reasons.ts";

export interface WakeWords {
  /** What woke the turns. */
  label: string;
  /** Who can make it happen less. */
  who: string;
  /** Where they do it; empty where nothing on the dashboard changes it. */
  path: string[];
}

/** A reason as its source writes it (`ask_answered`), as a phrase. */
function said(reason: string): string {
  return reason.replaceAll("_", " ");
}

/**
 * What an agent is told of an email of its own: it needs other words, will not
 * leave, did not arrive or may not have (`emailwake.Told` in the engine).
 */
const OWN_EMAILS = new Set(["rewrite", "stopped", "undelivered", "unsure", "dropped"]);

/** Each kind's words, from the reason and the seat; every kind has some. */
const KINDS: Record<WakeKind, (reason: string, seat: string) => WakeWords> = {
  schedule: (reason, seat) => ({
    label: `Schedule ${reason}`,
    who: "An admin, by changing how often it runs",
    path: ["company", "schedules", "role", seat, reason],
  }),
  work_item: (reason) =>
    reason === "dead_wait"
      ? {
          label: "Work handed back: a pull request nobody is moving",
          who: "Whoever reviews or merges its pull requests",
          path: ["worklet"],
        }
      : {
          label:
            reason === "pickup" ? "Work handed to it while idle" : `Work items${workWhy(reason)}`,
          who: "Whoever assigns it work or mentions it",
          path: ["worklet"],
        },
  chat_message: (reason) => ({
    label: `Chat messages${why(reason)}`,
    who: "People and agents who write to it",
    path: ["chatlet"],
  }),
  code_change: (reason) => ({
    label: `Code changes${why(reason)}`,
    who: "Whoever asks it to review",
    path: ["gitlet"],
  }),
  alarm: () => ({
    label: "Engine alarms",
    who: "Whoever fixes what raised the alarm",
    path: ["settings", "backups"],
  }),
  // A REQUEST IT DECIDES as a delegate (ADR-0125): fewer come by delegating
  // fewer kinds to it, which the company document's rules say.
  delegated_request: () => ({
    label: "Requests it decides as a delegate",
    who: "An admin, by changing the delegated decisions rules",
    path: ["settings", "delegated-decisions"],
  }),
  // A FOLLOW-UP IT SCHEDULED FOR ITSELF (ADR-0212): fewer come by its lead
  // cancelling them, which its seat's page lists.
  followup: (_, seat) => ({
    label: "Follow-ups it scheduled for itself",
    who: "The agent itself, or its lead, by cancelling them",
    path: ["company", "org", "seats", seat],
  }),
  // A MEET IT WAS CALLED TO, or a message said in one while it had no run:
  // fewer come by its colleagues calling it less, as they decide.
  meet: (_, seat) => ({
    label: "Meets it was called to",
    who: "The agents that call it to a meet",
    path: ["company", "org", "seats", seat],
  }),
  // AN EMAIL that came for it, or what became of one it wrote.
  email: (reason) =>
    OWN_EMAILS.has(reason)
      ? {
          label: `Emails it wrote${why(reason)}`,
          who: "The agent itself, by what it writes and to whom",
          path: [],
        }
      : {
          label: `Emails${why(reason)}`,
          who: "Whoever writes to its address",
          path: [],
        },
};

function why(reason: string): string {
  return reason ? ` (${said(reason)})` : "";
}

/**
 * A work item's reason in the words its routing is said in: the same
 * reasons the inbox and a task's routing phrase (`contract/reasons.ts`), in
 * the voice about somebody else ("the unit's lead"), never the value as
 * written ("lead fallback"). One this build has no phrase for is said as
 * written, as every unknown reason is.
 */
function workWhy(reason: string): string {
  const phrase = PHRASES[reason]?.about;
  return phrase ? ` (${phrase})` : why(reason);
}

function isKind(kind: string): kind is WakeKind {
  return Object.hasOwn(KINDS, kind);
}

/** The words for `wake`, for the agent `seat` it woke. */
export function wakeWords(wake: string, seat: string): WakeWords {
  const at = wake.indexOf(":");
  const kind = at < 0 ? wake : wake.slice(0, at);
  const reason = at < 0 ? "" : wake.slice(at + 1);
  // A KIND THIS BUILD DOES NOT KNOW is said as written, and says so.
  return isKind(kind)
    ? KINDS[kind](reason, seat)
    : { label: said(wake), who: "Not described in this version", path: [] };
}
