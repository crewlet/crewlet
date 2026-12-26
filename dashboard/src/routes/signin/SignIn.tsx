/**
 * `#/login?next=` — signing in, as a person or with the deployment's token.
 *
 * # One refusal, in the engine's words
 *
 * A failed sign-in is ONE answer at one deadline whatever went wrong — a login
 * nobody holds, a wrong password, a suspended person — so that the form is not
 * a roster of who works here. This screen keeps that: every refusal is shown
 * as the engine's own sentence (`lib/refusal.ts`), and nothing here branches
 * on WHY, because the engine deliberately does not say. The two answers that
 * are not refusals are read by their code: `second_factor_required`, reached
 * only by somebody whose password proved itself, which asks for the code; and
 * `429 throttled`, whose `Retry-After` is the wait before the next attempt is
 * even looked at, held on the button and said beside the refusal: read as
 * every `429`'s wait is (`throttledWaitMs`), so at most thirty seconds, and a
 * proxy's header or a date far off cannot hold the form shut until a reload.
 *
 * # The password form is always here; the token is the way in before anybody
 *
 * Password sign-in is always served — there is no deployment setting that
 * switches it off — so the form is never withheld. The deployment's own
 * credential — a Tier A token from `crewlet.yaml` — waits behind "Use an API
 * token instead": it is the way in before anybody has been invited, and on
 * the day sign-in itself is broken. On a deployment whose `/health` says
 * `identity: unclaimed` — nobody has JOINED yet, which an open invitation does
 * not change, since redeeming it is what creates its person — it is the ONLY
 * way in, so the token form comes first, open, with the primary button, and
 * the page says how to begin: sign in with the token, then invite yourself
 * from Company › Org chart. The password form is still served there, folded
 * behind "Sign in with a password instead", so the first thing a founder
 * tries is the one thing that works. `unknown` (a node that cannot read its identity estate) and a
 * `/health` that did not answer are not "unclaimed": they keep the ordinary
 * page, because telling somebody to invite a founder into a company that has
 * one is the wrong instruction to guess.
 *
 * # The token is sent once and kept nowhere
 *
 * It is exchanged for a one-hour session (`POST /auth/token`) and the field is
 * emptied: the cookie that comes back is the credential, and a page that also
 * kept the token would hand the one value that outlives every session to any
 * script that ran in it.
 *
 * # Arriving from a reset link is said, and its login is typed
 *
 * `?login=` fills the login and `?after=reset` says the password was just set
 * — what the reset screen's own "Sign in" sends — so somebody who was just told
 * which login to sign in with is not handed a blank form under a sentence about
 * an invitation. Neither is a credential: a link carrying either fills a field
 * and changes a sentence, nothing more.
 *
 * # A sign-out that left the session running is said
 *
 * `?after=still-open` is where a sign-out lands when the engine cleared this
 * browser's cookie and could not say the session is over (`lib/session.ts`). A
 * copy of that cookie would still sign in, so the page names what ends it.
 *
 * # Signed out from somewhere else is said
 *
 * A tab that was read by somebody (`lib/reader.ts`) and finds no session here
 * lost it without signing out in this tab — a sign-out made here empties the
 * tab's storage, its reader with it. Something else ended it: a sign-out from
 * another browser or tab, a password change, an administrator, or its own
 * deadline. The page says so rather than dropping the person on a plain form
 * as though they had never been signed in. The engine answers every refused
 * credential with one `401`, so the sentence names what can end a session
 * rather than guessing which one did; the person's own Account page lists
 * each session with what ended it. ONLY the engine's `401` says so: a node
 * behind on the identity log answers `503` precisely so a browser is never
 * told its session ended when it may not have, a proxy's `401` is no session
 * the engine refused, and a throttle or a dropped connection says nothing
 * either way. A `503` naming a wait is waited out and the session read again
 * (`readThroughWaits`).
 *
 * # Already signed in is said, not assumed
 *
 * A browser can arrive here holding a perfectly good session — the reader
 * asked to sign in as somebody else, or a request raced a step-up that
 * replaced the cookie. The screen says whose, and offers to carry on as them;
 * it does not send them on unasked, because "sign in as somebody else" is a
 * thing people mean.
 *
 * AND NOT ASKED TWICE: a reader the app routed here because the engine just
 * answered a request `401` (the `sign_in` need, `protocol/signin.ts`) holds no
 * session, which the engine has already said — asking `GET /auth/session`
 * again was one more refused request on every way a session ends.
 *
 * # Single sign-on waits below the form, and says why it did not finish
 *
 * A company that names an issuer has a button for it under the password form
 * (`SingleSignOn.tsx`). A sign-in through it that did not finish lands here
 * with a code in the address, said in this screen's own words
 * (`issuerWords.ts`), and one the company asks a second factor of draws the
 * code field alone. The page never goes to the issuer by itself, after a
 * sign-out least of all.
 *
 * # The console carries the engine's 401s, and nothing of ours
 *
 * A signed-out load's `GET /auth/session` answers `401`, and so does a
 * two-step sign-in's password step (`second_factor_required`); a browser logs
 * every 4xx a page loads, and no page can stop it. Neither is a fault to
 * dress up as something else: the cookie is `HttpOnly`, so only the engine
 * can say nobody is signed in, and a `200` from `/auth/login` always opened a
 * session. What this screen keeps is that each is ONE request, and that it
 * writes nothing to the console itself — a refusal is drawn on the form.
 */

import { useEffect, useState } from "react";
import { Button, Callout, Disclosure, FormField, Input, Text, InlineCode } from "@crewlethq/ui";
import { useRoute } from "~/app/router.tsx";
import { currentReader } from "~/lib/reader.ts";
import { fmtWait } from "~/lib/format.ts";
import { refusalText } from "~/lib/refusal.ts";
import { STILL_OPEN, useSignedIn, type SignedInAs } from "~/lib/session.ts";
import {
  auth,
  currentSessionNeed,
  readThroughWaits,
  RestError,
  throttledWaitMs,
  type SessionAnswer,
} from "~/protocol/index.ts";
import { issuerWords } from "./issuerWords.ts";
import { SignInPage } from "./SignInPage.tsx";
import { IssuerFactor, SingleSignOn, useIssuerError, useIssuerSignIn } from "./SingleSignOn.tsx";
import { useWait } from "./useWait.ts";

export function SignIn() {
  const query = useRoute().query;
  const next = query.get("next");
  const typed = query.get("login") ?? "";
  const reset = query.get("after") === "reset";
  const stillOpen = query.get("after") === STILL_OPEN;
  const signedIn = useSignedIn();

  const [unclaimed, setUnclaimed] = useState(false);
  // UNDEFINED UNTIL `/auth/session` HAS ANSWERED, and null once it answered
  // nobody: a tab holding a good session must not flash "you were signed out"
  // for the round trip it takes to say so, nor on an answer that was no answer.
  // NULL AT ONCE where the engine's `401` routed the reader here — see the
  // package doc.
  const [routed] = useState(() => currentSessionNeed() === "sign_in");
  const [current, setCurrent] = useState<SessionAnswer | null | undefined>(
    routed ? null : undefined,
  );
  // AS THE PAGE OPENED: a sign-in records the next reader before it moves on.
  const [read] = useState(() => currentReader() !== null);
  const issuerError = useIssuerError();
  const offersIssuer = useIssuerSignIn();
  const [startedAgain, setStartedAgain] = useState(false);

  useEffect(() => {
    let live = true;
    const reading = new AbortController();
    auth.firstPerson().then(
      (identity) => live && setUnclaimed(identity === "unclaimed"),
      // AN UNREAD ANSWER IS NOT "UNCLAIMED" — see the package doc.
      () => {},
    );
    if (!routed) {
      readThroughWaits((signal) => auth.session(signal), reading.signal).then(
        (session) => live && setCurrent(session),
        // NOBODY SIGNED IN is the engine's 401, which is why this screen is
        // usually open. Anything else — a 503 naming no wait, a proxy's 401,
        // a throttle, the network — says nothing about this browser's
        // session, so it stays unanswered and the page claims nothing.
        (err: unknown) => {
          if (live && err instanceof RestError && err.needsSignIn) setCurrent(null);
        },
      );
    }
    return () => {
      live = false;
      reading.abort();
    };
  }, [routed]);

  if (issuerError === "issuer_second_factor" && !startedAgain) {
    return (
      <IssuerFactor
        onSignedIn={(answer) => signedIn(answer, next)}
        onStartAgain={() => setStartedAgain(true)}
      />
    );
  }
  // NOBODY HAS JOINED, so nobody is linked: only somebody who just came back
  // from the issuer is offered it, on a node yet to hear that they joined.
  const singleSignOn = offersIssuer && (!unclaimed || issuerError !== null) && (
    <SingleSignOn
      label="Continue with single sign-on"
      next={next}
      start={() => auth.startIssuer()}
    />
  );
  return (
    <SignInPage
      title="Sign in to Crewlet"
      lede={
        unclaimed
          ? "Nobody has joined yet. Sign in with an API token."
          : reset
            ? "Your password is set. Sign in below."
            : "Sign in with your login or email."
      }
    >
      {stillOpen && (
        <Callout variant="warning" title="Signed out in this browser">
          Your session may still be open. Sign in again and use Sign out everywhere.
        </Callout>
      )}
      {issuerError === "issuer_joined" ? (
        <Callout variant="neutral" title="You’ve joined">
          Continue with single sign-on to sign in.
        </Callout>
      ) : (
        issuerError !== null &&
        !startedAgain && (
          <Callout variant="warning" role="alert" title="Single sign-on didn’t finish">
            {issuerWords("sign-in", issuerError)}
          </Callout>
        )
      )}
      {read && current === null && issuerError === null && (
        <Callout variant="warning" title="You were signed out">
          Your session ended. Sign in again.
        </Callout>
      )}
      {current && (
        <Callout
          variant="neutral"
          action={
            <Button size="small" variant="secondary" onClick={() => signedIn(current, next)}>
              Continue as {current.login}
            </Button>
          }
        >
          Signed in as <InlineCode close=".">{current.login}</InlineCode> Signing in here switches
          accounts.
        </Callout>
      )}
      {unclaimed ? (
        <>
          <Callout variant="neutral" title="Getting started">
            Sign in with your API token, then invite yourself from Company › Structure.
          </Callout>
          <TokenForm open onSignedIn={(answer) => signedIn(answer, next)} />
          {/* THE TOKEN IS THE ONLY WAY IN before anybody joins, so the password
              form, which is always served, waits folded below it. */}
          <Disclosure title="Sign in with a password instead" size="compact" variant="aside">
            <PasswordForm
              focus={false}
              typed={typed}
              onSignedIn={(answer) => signedIn(answer, next)}
            />
          </Disclosure>
          {singleSignOn}
        </>
      ) : (
        <>
          <PasswordForm focus typed={typed} onSignedIn={(answer) => signedIn(answer, next)} />
          {singleSignOn}
          <TokenForm open={false} onSignedIn={(answer) => signedIn(answer, next)} />
        </>
      )}
    </SignInPage>
  );
}

function PasswordForm({
  focus,
  typed,
  onSignedIn,
}: {
  /** Whether the form takes the focus: not where the token is the way in. */
  focus: boolean;
  /** A login already known — `?login=` — or "". The password takes the focus then. */
  typed: string;
  onSignedIn: (answer: SignedInAs) => void;
}) {
  const [login, setLogin] = useState(typed);
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  // SET BY THE ENGINE, never guessed: it asks for the code only once the
  // password has proved itself, and only for a person who holds a factor.
  const [asked, setAsked] = useState(false);
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const [left, hold] = useWait();
  const waiting = left > 0;

  // A CHANGED LOGIN OR PASSWORD IS A NEW ATTEMPT, and the code prompt was an
  // answer about the old one.
  function changeCredentials(apply: () => void) {
    apply();
    setAsked(false);
    setCode("");
  }

  const ready = login.trim() !== "" && password !== "" && (!asked || code.trim() !== "");

  async function submit() {
    if (busy || waiting || !ready) return;
    setBusy(true);
    setRefusal(null);
    try {
      const answer = await auth.login({
        login: login.trim(),
        password,
        ...(asked ? { code: code.trim() } : {}),
      });
      onSignedIn(answer);
    } catch (err) {
      // THE ENGINE'S ASK ALONE: a gateway's JSON naming the code asks for no
      // second factor ([RestError.unanswered]).
      if (err instanceof RestError && !err.unanswered && err.code === "second_factor_required") {
        setAsked(true);
        return;
      }
      // THE WAIT IS HELD AS `throttledWaitMs` READS IT, bounded, and the refusal
      // says the wait the button holds rather than the header's.
      const held =
        err instanceof RestError && err.status === 429
          ? throttledWaitMs(err.retryAfterSeconds)
          : null;
      if (held !== null) hold(held);
      // A CODE IS SPENT OR WRONG after one try, so it is not left to be sent
      // again; the password stays, because retyping it is not what fixes a
      // code.
      setCode("");
      setRefusal(refusalText(err, held === null ? undefined : held / 1000));
    } finally {
      setBusy(false);
    }
  }

  return (
    <form
      className="signin-form"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <FormField label="Login or email address">
        {(field) => (
          <Input
            id={field.id}
            aria-describedby={field.describedBy}
            name="username"
            autoComplete="username"
            autoFocus={focus && typed === ""}
            width="full"
            spellCheck={false}
            value={login}
            onChange={(e) => changeCredentials(() => setLogin(e.target.value))}
          />
        )}
      </FormField>
      <FormField label="Password">
        {(field) => (
          <Input
            id={field.id}
            aria-describedby={field.describedBy}
            type="password"
            name="password"
            autoComplete="current-password"
            autoFocus={focus && typed !== ""}
            width="full"
            value={password}
            onChange={(e) => changeCredentials(() => setPassword(e.target.value))}
          />
        )}
      </FormField>
      {asked && (
        <FormField label="Code" helper="The 6-digit code from your app, or a recovery code.">
          {(field) => (
            <Input
              id={field.id}
              aria-describedby={field.describedBy}
              name="code"
              autoComplete="one-time-code"
              autoFocus
              width="full"
              spellCheck={false}
              value={code}
              onChange={(e) => setCode(e.target.value)}
            />
          )}
        </FormField>
      )}
      {refusal && (
        <Callout variant="danger" role="alert">
          {refusal}
        </Callout>
      )}
      <Button type="submit" variant="primary" disabled={busy || waiting || !ready}>
        {busy ? "Signing in" : waiting ? `Try again ${fmtWait(left)}` : "Sign in"}
      </Button>
      <Text as="p" variant="caption" tone="secondary">
        Forgot your password? Ask an admin for a reset link.
      </Text>
    </form>
  );
}

function TokenForm({
  open,
  onSignedIn,
}: {
  /** Open from the start where the token is the only way in: nobody invited yet. */
  open: boolean;
  onSignedIn: (answer: SignedInAs) => void;
}) {
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);

  async function submit() {
    const value = typed.trim();
    if (busy || value === "") return;
    setBusy(true);
    setRefusal(null);
    try {
      const answer = await auth.exchangeToken(value);
      setTyped("");
      onSignedIn(answer);
    } catch (err) {
      setRefusal(refusalText(err));
    } finally {
      setBusy(false);
    }
  }

  const form = (
    <form
      className="signin-form"
      onSubmit={(e) => {
        e.preventDefault();
        void submit();
      }}
    >
      <FormField label="API token" helper="A token from api.auth.tokens. Signs you in for an hour.">
        {(field) => (
          <Input
            id={field.id}
            aria-describedby={field.describedBy}
            type="password"
            autoComplete="off"
            autoFocus={open}
            width="full"
            spellCheck={false}
            value={typed}
            onChange={(e) => setTyped(e.target.value)}
          />
        )}
      </FormField>
      {refusal && (
        <Callout variant="danger" role="alert">
          {refusal}
        </Callout>
      )}
      <Button
        type="submit"
        variant={open ? "primary" : "secondary"}
        disabled={busy || typed.trim() === ""}
      >
        {busy ? "Signing in" : "Sign in with token"}
      </Button>
    </form>
  );

  if (open) return form;
  return (
    <Disclosure title="Use an API token instead" size="compact" variant="aside">
      {/* THE CAPTION STEP, the field helpers' own, so the aside reads quieter
          than the form it sits under. */}
      <Text as="p" variant="caption" tone="secondary">
        For first-time setup, or when password sign-in fails.
      </Text>
      {form}
    </Disclosure>
  );
}
