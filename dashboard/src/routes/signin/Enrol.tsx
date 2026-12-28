/**
 * `#/enrol?next=` — the second factor a deployment requires before anything
 * else.
 *
 * # Where a browser lands, and why it cannot be anywhere else
 *
 * Where the company requires a second factor (its default), a sign-in that
 * proved a password and no second factor opens a session that may do exactly
 * three things: say who it is, enrol a factor, and re-confirm the password.
 * Every other route answers `403 second_factor_enrolment_required` — the
 * socket's handshake included — so a sign-in that answers that status comes
 * here, and so does a browser that meets the refusal anywhere later (a reload,
 * a session opened in another tab).
 *
 * # Enrolling replaces the session
 *
 * The engine answers the enrolment with a WHOLE session in place of the
 * restricted one, its cookie on the response. So this screen issues the first
 * recovery codes on that session, and only then carries the person on to
 * `next` — re-dialling the socket, which was refused under the old one.
 */

import { useState } from "react";
import { Button, useToast } from "@crewlethq/ui";
import { useRoute } from "~/app/router.tsx";
import { refusalText } from "~/lib/refusal.ts";
import { goSignIn, signOut, useSignedIn, type SignedInAs } from "~/lib/session.ts";
import { useClient } from "~/lib/store-hooks.ts";
import { FirstRecoveryCodes, SecondFactorSetup } from "./SecondFactor.tsx";
import { SignInPage } from "./SignInPage.tsx";

export function Enrol() {
  const next = useRoute().query.get("next");
  const signedIn = useSignedIn();
  // THE WHOLE SESSION THE ENROLMENT OPENED, which says who it is: the sign-in
  // that led here recorded the same person, and what carries on is decided
  // against it like any other sign-in's answer.
  const [enrolled, setEnrolled] = useState<SignedInAs | null>(null);
  // THE FACTOR IS SET AND THIS NODE HAS NOT APPLIED IT, so the session is still
  // the one that may only enrol: signing in with the code is the way on.
  const [signInAgain, setSignInAgain] = useState<string | null>(null);

  if (signInAgain) {
    return (
      <SignInPage title="Two-step verification is set up" lede={signInAgain}>
        <Button variant="primary" onClick={goSignIn}>
          Sign in again
        </Button>
      </SignInPage>
    );
  }
  return (
    <SignInPage
      title={enrolled ? "Save your recovery codes" : "Set up two-step verification"}
      lede={enrolled ? undefined : "This company requires it."}
    >
      {enrolled ? (
        <FirstRecoveryCodes onDone={() => signedIn(enrolled, next)} />
      ) : (
        <>
          <SecondFactorSetup
            onEnrolled={(answer) =>
              answer.detail
                ? setSignInAgain(answer.detail)
                : setEnrolled(answer.session ?? { status: "signed_in" })
            }
          />
          <SignOutInstead />
        </>
      )}
    </SignInPage>
  );
}

/**
 * THE WAY OUT of a screen nothing else opens past: somebody without their
 * phone, or signed in to the wrong account, is otherwise stuck here.
 */
function SignOutInstead() {
  const toast = useToast();
  const { socket } = useClient();
  return (
    <div>
      <Button
        size="small"
        variant="ghost"
        onClick={() => {
          signOut(socket).catch((err: unknown) =>
            toast.failed(`Signing out didn’t go through. ${refusalText(err)}`),
          );
        }}
      >
        Sign out
      </Button>
    </div>
  );
}
