/**
 * What a person is told when they come back from single sign-on without a
 * session, or without the link they went for: why, and what to do next, on the
 * sign-in, on an invitation and on their own Account.
 *
 * THE ADDRESS CARRIES A CODE AND THE WORDS ARE OURS, unlike a refusal of a
 * request, whose words are the engine's: anybody can write an address, so
 * nothing in it is ever drawn. A code with no words here is said as
 * [UNFINISHED], never by its name.
 *
 * NULL IS A CODE THAT PLACE IS NEVER SENT, OR ONE THAT TELLS IT NOTHING, and is
 * said as one it does not know: each table names every outcome, so one the
 * engine grew does not compile until every place has decided what to say of it.
 */

import { ISSUER_RETURNS } from "~/contract/identity.ts";

export type IssuerReturn = (typeof ISSUER_RETURNS)[number];

/** Where the browser landed. */
export type IssuerPlace = "sign-in" | "invitation" | "account";

const WORDS: Record<IssuerPlace, Record<IssuerReturn, string | null>> = {
  "sign-in": {
    issuer_flight_lost: "It took too long, or started in another browser. Try again.",
    issuer_cancelled: "It was cancelled. Try again, or use your password.",
    issuer_refused: "Your company’s sign-in service refused it. Try again, or ask an admin.",
    issuer_invitation_refused: null,
    issuer_unavailable: "It isn’t answering right now. Try again soon, or use your password.",
    issuer_not_member:
      "That account isn’t linked to anyone here. Use your password, or ask an admin for an invitation.",
    issuer_address_mismatch: null,
    issuer_taken: null,
    issuer_login_taken: null,
    issuer_seat_taken: null,
    // DRAWN AS A SCREEN OF THEIR OWN (`SignIn.tsx`), not as a sentence.
    issuer_second_factor: null,
    issuer_joined: null,
    issuer_second_factor_missing:
      "Your company also asks for two-step verification, and you haven’t set it up. Ask an admin for a sign-in link.",
    issuer_unfinished: null,
    sign_in_refused: "You can’t sign in with that account right now. Try again, or ask an admin.",
    invite_spent: null,
  },
  invitation: {
    issuer_flight_lost: "It took too long, or started in another browser.",
    issuer_cancelled:
      "It was cancelled, or your company has no free place there. If you didn’t cancel it, ask an admin.",
    issuer_refused: "Your company’s sign-in service refused it.",
    issuer_invitation_refused:
      "Your company’s sign-in service refused this invitation. Ask an admin to look into it.",
    issuer_unavailable: "Single sign-on isn’t answering right now.",
    issuer_not_member: null,
    issuer_address_mismatch:
      "You signed in with a different email address. Use the one your invitation was sent to.",
    issuer_taken: "That account already belongs to someone here. Sign in with it instead.",
    issuer_login_taken:
      "Someone else took that login meanwhile. Open your invitation link again and choose another.",
    issuer_seat_taken:
      "Someone else already has this invitation’s seat. Ask whoever sent it for a new one.",
    issuer_second_factor: null,
    issuer_joined: null,
    issuer_second_factor_missing: null,
    issuer_unfinished: null,
    sign_in_refused: "That account can’t be used right now. Ask an admin.",
    // DRAWN AS THE INVITATION'S OWN "can't be used" page (`Invite.tsx`).
    invite_spent: null,
  },
  account: {
    issuer_flight_lost: "It took too long, or you signed out on the way. Try again.",
    issuer_cancelled: "It was cancelled. Try again.",
    issuer_refused: "Your company’s sign-in service refused it. Try again, or ask an admin.",
    issuer_invitation_refused: null,
    issuer_unavailable: "It isn’t answering right now. Try again soon.",
    issuer_not_member: null,
    issuer_address_mismatch: null,
    issuer_taken: "That account is already linked to someone else here. Use your own.",
    issuer_login_taken: null,
    issuer_seat_taken: null,
    issuer_second_factor: null,
    issuer_joined: null,
    issuer_second_factor_missing: null,
    // IT MAY BE SAVED ALL THE SAME, and the line below says whether it is.
    issuer_unfinished: "Something went wrong on the way. If it isn’t linked below, try again.",
    sign_in_refused: "That account can’t be used right now. Try again, or ask an admin.",
    invite_spent: null,
  },
};

/** What is said of anything else, true whatever happened. */
export const UNFINISHED = "Something went wrong on the way. Try again.";

/** What `place` knows `code` to mean, or null: nothing is then known of what was done. */
export function issuerSays(place: IssuerPlace, code: string): string | null {
  const known = ISSUER_RETURNS.find((name) => name === code);
  return known ? WORDS[place][known] : null;
}

/** Why `code` stopped a sign-in, a redemption or a link, as `place` says it. */
export function issuerWords(place: IssuerPlace, code: string): string {
  return issuerSays(place, code) ?? UNFINISHED;
}

/** The returns to an invitation whose own words name the way on, so the link is not
 *  offered beside them as the same thing tried again. */
export const WAY_ON_NAMED: readonly string[] = [
  "issuer_taken",
  "issuer_login_taken",
  "issuer_seat_taken",
  "issuer_invitation_refused",
  "sign_in_refused",
] satisfies IssuerReturn[];
