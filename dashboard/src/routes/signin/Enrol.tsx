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
 * restricted one, its cookie on the response, and the first recovery codes it
 * issued in the same write. So this screen shows the codes, and only then
 * carries the person on to `next` — re-dialling the socket, which was refused
 * under the old one.
 *
 * # Or ends it, where the company signs the person in through its issuer
 *
 * A password the company's `password_sign_in` refuses may only set up the
 * second factor, so its enrolment answers no session: the codes are shown and
 * the person goes on to sign in with single sign-on.
 */

import { useState } from "react";
import { Button, useToast } from "@crewlethq/ui";
import { useNavigator, useRoute } from "~/app/router.tsx";
import { refusalText } from "~/lib/refusal.ts";
import { signOut, useSignedIn, type SignedInAs } from "~/lib/session.ts";
import { useClient } from "~/lib/store-hooks.ts";
import { FirstRecoveryCodes, SecondFactorSetup } from "./SecondFactor.tsx";
import { SignInPage } from "./SignInPage.tsx";

export function Enrol() {
  const next = useRoute().query.get("next");
  const signedIn = useSignedIn();
  const nav = useNavigator();
  // WHAT THE ENROLMENT ANSWERED: the whole session it opened, which says who
  // it is and is carried on like any other sign-in's answer, or none where the
  // person signs in through single sign-on next; and the first codes.
  const [enrolled, setEnrolled] = useState<{
    session: SignedInAs | null;
    codes: string[];
  } | null>(null);

  // ON TO WHERE THE PERSON WAS GOING, or to single sign-on's sign-in.
  const onward = (session: SignedInAs | null) =>
    session ? signedIn(session, next) : nav.replace(["login"], next ? { next } : {});

  return (
    <SignInPage
      title={enrolled ? "Save your recovery codes" : "Set up two-step verification"}
      lede={
        enrolled
          ? enrolled.session
            ? undefined
            : "Two-step verification is set up. Next, sign in with single sign-on."
          : "This company requires it."
      }
    >
      {enrolled ? (
        <FirstRecoveryCodes codes={enrolled.codes} onDone={() => onward(enrolled.session)} />
      ) : (
        <>
          <SecondFactorSetup
            onEnrolled={(answer) => {
              const session = answer.session ?? null;
              // NO CODES TO SAVE where the person already held a set: on at once.
              if (answer.recovery_codes?.length) {
                setEnrolled({ session, codes: answer.recovery_codes });
              } else {
                onward(session);
              }
            }}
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
