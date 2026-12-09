/**
 * Signing in through the node's issuer, as the screens say it: where the
 * browser goes, what it finds when it comes back, and where it goes after.
 *
 * # The issuer is never named
 *
 * The engine answers whether a node signs people in through an issuer and
 * never which one (`/auth/config`), so every sentence here says "single
 * sign-on": the company's own sign-in page, which the person knows by sight.
 *
 * # A round trip keeps where the person was going
 *
 * The issuer returns the browser to the engine, which lands it on the sign-in
 * screen (`#/login?issuer=signed_in`, or `issuer_error=` naming why it did
 * not finish). `next` cannot ride that trip in a URL the issuer sees, so it is
 * kept in this tab's `sessionStorage` for as long as a flight lives, and read
 * back through `safeNext` like any other `next`.
 *
 * # Nothing goes on its own
 *
 * A page that finds no session waits for the person to press the button
 * (ADR-0185): a tab that went back to the issuer by itself would sign a person
 * back in through a live issuer session moments after they signed out here.
 */

import { safeNext } from "./session.ts";

const NEXT_KEY = "crewlet.issuer-next";

/** How long a kept `next` is honoured: the engine's flight lives ten minutes. */
const NEXT_LIFETIME_MS = 10 * 60 * 1000;

/** Send the browser to the issuer, at the address the engine answered. */
export function goToIssuer(authorizationURL: string): void {
  window.location.assign(authorizationURL);
}

/** Keep `next` for a sign-in's return from the issuer, which carries none. */
export function rememberIssuerNext(next: string | null): void {
  try {
    sessionStorage.setItem(NEXT_KEY, JSON.stringify({ next: safeNext(next), at: Date.now() }));
  } catch {
    // A browser that refuses storage lands on the home screen afterwards
    // rather than where the person was going; the sign-in itself is unchanged.
  }
}

/**
 * The `next` kept for this tab's return from the issuer, or null where none
 * was kept or it is older than a flight. Reading it leaves it in place, so a
 * second factor asked after the return still goes where the person was going.
 */
export function issuerNext(): string | null {
  let raw: string | null;
  try {
    raw = sessionStorage.getItem(NEXT_KEY);
  } catch {
    return null;
  }
  if (!raw) return null;
  let kept: { next?: unknown; at?: unknown };
  try {
    kept = JSON.parse(raw) as typeof kept;
  } catch {
    // NOT WHAT `rememberIssuerNext` WROTE: nothing to honour.
    return null;
  }
  if (typeof kept.next !== "string" || typeof kept.at !== "number") return null;
  const age = Date.now() - kept.at;
  return age >= 0 && age <= NEXT_LIFETIME_MS ? safeNext(kept.next) : null;
}

/** Forget the kept `next`, once a sign-in has used it. */
export function forgetIssuerNext(): void {
  try {
    sessionStorage.removeItem(NEXT_KEY);
  } catch {
    // Nothing was kept where storage is refused.
  }
}

/** How a screen says one way a return from the issuer did not finish. */
export interface IssuerOutcome {
  title: string;
  body: string;
  /** Whether trying single sign-on again is the way on. */
  retry: boolean;
}

/**
 * What the engine's `issuer_error=` names, in words, for a sign-in or a join
 * (`signIn`) or for linking an account from the Account page (`link`). An
 * outcome this build does not name is said as one that did not finish.
 */
export function issuerOutcome(code: string, during: "signIn" | "link"): IssuerOutcome {
  switch (code) {
    case "issuer_flight_lost":
      return {
        title: during === "link" ? "Linking didn’t finish" : "That sign-in didn’t finish",
        body: "It took too long, or began in another tab. Try again.",
        retry: true,
      };
    case "issuer_cancelled":
      return {
        title: "Single sign-on didn’t sign you in",
        body: "It was cancelled there, or your account there couldn’t sign in. Nothing changed here.",
        retry: true,
      };
    case "issuer_refused":
      return {
        title: "Single sign-on’s answer wasn’t accepted",
        body: "Crewlet couldn’t confirm who single sign-on said you are, so nobody was signed in. Try again, or ask an admin.",
        retry: true,
      };
    case "issuer_unavailable":
      return {
        title: "Single sign-on isn’t answering",
        body: "Try again in a moment.",
        retry: true,
      };
    case "issuer_not_member":
      return {
        title: "You’re not a member of this company",
        body: "Nobody here uses the account you signed in with at single sign-on. Sign in with the account you joined with, or ask an admin for an invitation.",
        retry: true,
      };
    case "issuer_address_mismatch":
      return {
        title: "This invitation is for another account",
        body: "The account you signed in with at single sign-on isn’t the address this invitation was sent to. Sign out there, then join with the invited address.",
        retry: false,
      };
    case "issuer_taken":
      return {
        title: "That account is already in use here",
        body:
          during === "link"
            ? "Someone else here already signs in with that single sign-on account. Link the account that is yours."
            : "Someone else here already signs in with that single sign-on account. Join with your own account, or ask an admin.",
        retry: false,
      };
    case "issuer_second_factor_missing":
      return {
        title: "Two-step verification isn’t set up",
        body: "This company asks for a code from your authenticator app after single sign-on, and you haven’t set one up. Ask an admin for a sign-in link to set it up.",
        retry: false,
      };
    case "sign_in_refused":
      return {
        title: "You can’t sign in to this company",
        body: "Your account here isn’t active. Ask an admin.",
        retry: false,
      };
    case "invite_spent":
      return {
        title: "This invitation can’t be used",
        body: "It was used, withdrawn or has expired. Ask whoever sent it for a new one.",
        retry: false,
      };
    default:
      return {
        title: "Single sign-on didn’t finish",
        body: "Try again, or ask an admin.",
        retry: true,
      };
  }
}
