/**
 * What a person is told when they come back from single sign-on without a
 * session: why, and what to do next, on the sign-in and on an invitation.
 *
 * THE ADDRESS CARRIES A CODE AND THE WORDS ARE OURS, unlike a refusal of a
 * request, whose words are the engine's: anybody can write an address, so
 * nothing in it is ever drawn. A code with no words here is said as
 * [UNFINISHED], never by its name.
 *
 * NULL IS A CODE THAT PLACE IS NEVER SENT, said as one it does not know: each
 * table names every outcome, so one the engine grew does not compile until
 * both places have decided what to say of it.
 */

import { ISSUER_RETURNS } from "~/contract/identity.ts";

export type IssuerReturn = (typeof ISSUER_RETURNS)[number];

/** Where the browser landed. */
export type IssuerPlace = "sign-in" | "invitation";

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
    // DRAWN AS A SCREEN OF THEIR OWN (`SignIn.tsx`), not as a sentence.
    issuer_second_factor: null,
    issuer_joined: null,
    issuer_second_factor_missing:
      "Your company also asks for two-step verification, and you haven’t set it up. Ask an admin for a sign-in link.",
    sign_in_refused: "You can’t sign in with that account right now. Try again, or ask an admin.",
    invite_spent: null,
  },
  invitation: {
    issuer_flight_lost: "It took too long, or started in another browser.",
    issuer_cancelled: "It was cancelled, or your company’s sign-in service has no room for you.",
    issuer_refused: "Your company’s sign-in service refused it.",
    issuer_invitation_refused:
      "Your company’s sign-in service refused this invitation. Ask an admin to look into it.",
    issuer_unavailable: "Single sign-on isn’t answering right now.",
    issuer_not_member: null,
    issuer_address_mismatch:
      "You signed in with a different email address. Use the one your invitation was sent to.",
    issuer_taken: "That account already belongs to someone here. Sign in with it instead.",
    issuer_second_factor: null,
    issuer_joined: null,
    issuer_second_factor_missing: null,
    sign_in_refused: "That account can’t be used right now. Ask an admin.",
    // DRAWN AS THE INVITATION'S OWN "can't be used" page (`Invite.tsx`).
    invite_spent: null,
  },
};

/** What is said of anything else, true whatever happened. */
export const UNFINISHED = "Something went wrong on the way. Try again.";

/** Why `code` stopped a sign-in, or a redemption, as `place` says it. */
export function issuerWords(place: IssuerPlace, code: string): string {
  const known = ISSUER_RETURNS.find((name) => name === code);
  return (known && WORDS[place][known]) ?? UNFINISHED;
}
