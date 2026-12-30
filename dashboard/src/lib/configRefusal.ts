/**
 * A refused write of the company document, in one sentence a person can act
 * on: the one wording every settings screen that writes `/config` shows.
 *
 * THE ENGINE'S OWN WORDS WHERE IT WROTE ANY. A refusal of the document names
 * each failure in a sentence of its own (`problems`, in a person's words
 * where the rule wrote them), a node that serves no write now says why, and a
 * managed document names who manages it; this adds only what the
 * answer cannot know: that a conflict is cleared by reading again, and that a
 * write nobody answered may have landed.
 *
 * NEVER THE ANSWER'S `hint`. That is the engine's advice to a program calling
 * the API: a route to send ("PATCH /iam/people/{person} with seat"), a header
 * to set, a CLI command. Drawn after the message it told a person who
 * pressed Save to send a request they cannot send, and once shouted "the
 * WHOLE document a write produces is validated" at them. What a person can do
 * is in the problems' own words and in the screen around them.
 */

import {
  managedSentence,
  notServingSentence,
  unsettledSentence,
  type ConfigRefusal,
} from "~/protocol/configAnswer.ts";
import type { ConfigProblem } from "~/protocol/types.ts";
import { configGuardedReason } from "./useWriteAccess.ts";

/** A refusal as a screen says it. */
export interface RefusalWords {
  readonly message: string;
  /** Reading the document again is the way forward. */
  readonly reload: boolean;
  /** The answer to a write was lost, so nobody can say that nothing was saved. */
  readonly unconfirmed?: true;
  /** A feature the company's plan withholds: the plan page to ask for it on. */
  readonly planPage?: string;
}

/** A problem in a person's words: the engine's own, else its line without the path. */
export function problemWords(problem: Pick<ConfigProblem, "path" | "message" | "said">): string {
  if (problem.said) return problem.said;
  const prefix = `${problem.path}: `;
  return problem.message.startsWith(prefix)
    ? problem.message.slice(prefix.length)
    : problem.message;
}

/**
 * What was asked of the engine: a `read` that opens a form, a `check` a save makes before it
 * writes (its own read and its dry run), or the `write`. ONLY THE WRITE may have landed where
 * its answer was lost: the others store nothing, whoever answered.
 */
export type Asked = "read" | "check" | "write";

/**
 * What a refusal of `asked` says. `reread` is the sentence a conflict ends with, in the
 * screen's own words for what it draws ("Reload to see the limits as they
 * are now.").
 */
export function configRefusalWords(
  refusal: ConfigRefusal | { readonly kind: "none" },
  reread: string,
  asked: Asked,
): RefusalWords {
  switch (refusal.kind) {
    case "guarded":
      return { message: configGuardedReason(refusal.code), reload: false };
    case "managed":
      return { message: managedSentence(refusal.managedBy), reload: false };
    case "conflict":
      return {
        message: `The company's configuration changed since this was read, so nothing was saved. ${reread}`,
        reload: true,
      };
    case "draining":
    case "starting":
    case "engine_failed":
    case "engine_stopped":
      return { message: notServingSentence(refusal), reload: false };
    case "unavailable":
      // The engine's own sentence: what stopped it, that nothing was
      // stored, and that waiting clears it.
      return { message: refusal.detail, reload: false };
    case "unsettled":
      if (asked === "read") {
        return { message: `${unsettledSentence(refusal)} Reload to try again.`, reload: true };
      }
      if (asked === "check") {
        return {
          message: `${unsettledSentence(refusal)} Nothing was saved. Try again.`,
          reload: false,
        };
      }
      // A WRITE THAT STORED ITS REVISION and lost the answer to its
      // activation names it: sending the change again would make a second
      // revision over it if it landed, so the sentence says how to look.
      if (refusal.storedRevisionId) {
        return {
          message: storedUnconfirmedSentence(
            refusal.storedRevisionId,
            refusal.node ?? "",
            "Reload",
          ),
          reload: true,
          unconfirmed: true,
        };
      }
      return {
        message: `${unsettledSentence(refusal)} The change may or may not have landed. Reload before trying again.`,
        reload: true,
        unconfirmed: true,
      };
    case "none":
      return { message: "No company is configured yet.", reload: false };
    case "problems":
      return {
        // A PERSON'S WORDS where the rule wrote them (`said`), the
        // operator's line otherwise.
        message:
          refusal.problems.map((p) => p.said || p.message).join(" ") || "The engine refused it.",
        reload: false,
        ...(refusal.planPage ? { planPage: refusal.planPage } : {}),
      };
  }
}

/**
 * What a write that stored `revision` and got no answer to its activation
 * says: the engine's `503` with `outcome: "unknown"`, in the words of its own
 * remedy. The revision is in the history of the node that stored it alone,
 * so that is where it is reverted to if it is not the company. `look` is how
 * the screen it is said on shows the active revision: "Reload" on one that
 * draws it, "Open Configuration" on one that only wrote it.
 */
export function storedUnconfirmedSentence(revision: string, node: string, look: string): string {
  const id = revision.slice(0, 10);
  const where = node ? ` on node ${node}` : "";
  return (
    `The change was stored as revision ${id}${where}, and the fleet did not confirm it, ` +
    `so it may or may not be running. Don't send it again. ${look}: if the active revision ` +
    `is not ${id}, revert to ${id} from the history${node ? `, on node ${node}` : ""}.`
  );
}
