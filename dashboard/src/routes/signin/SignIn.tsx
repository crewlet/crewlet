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
 * # The ways in are the company's: single sign-on, a password, or both
 *
 * `/auth/config` says whether this node signs people in through an issuer and
 * who may still use a password (`password_sign_in`, always `everyone` with no
 * issuer), and the page offers exactly that: the single sign-on button first,
 * then the password form open (`everyone`), folded for administrators
 * (`admins`, the way in while the issuer is down), or not at all (`off`). A
 * password just set from a reset link is still offered, since its one use
 * there is setting up a second factor. The page draws nothing until it knows,
 * so a form the company turned off never flashes; a posture that could not be
 * read draws the password form, which the engine decides anyway.
 *
 * The deployment's own credential, a Tier A token from `crewlet.yaml`, waits
 * behind "Use an API token instead" on every node: it is the way in before
 * anybody has been invited, and on the day sign-in itself is broken. On a
 * deployment whose `/health` says `identity: unclaimed` (nobody has JOINED
 * yet, which an open invitation does not change, since redeeming it is what
 * creates its person) it is the ONLY way in, so the token form comes first,
 * open, with the primary button, and the page says how to begin: sign in with
 * the token, then invite yourself from Company › Structure. `unknown` (a node
 * that cannot read its identity estate) and a `/health` that did not answer
 * are not "unclaimed": they keep the ordinary page, because telling somebody
 * to invite a founder into a company that has one is the wrong instruction to
 * guess.
 *
 * # Single sign-on comes back here
 *
 * The issuer returns the browser to the engine, which lands it on this screen
 * (`lib/issuer.ts`): `?issuer=signed_in` once a session is open, which this
 * screen carries on as any sign-in, to where the person was going or to set
 * up a second factor; `?issuer_error=issuer_second_factor` where the company
 * asks the person's own code, which the screen asks for; or another
 * `issuer_error` saying why nobody was signed in, above the ways in. Nothing
 * here goes back to the issuer by itself: a signed-out tab that did would
 * sign the person in again through a live issuer session.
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
 * either way.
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

import { useEffect, useRef, useState } from "react";
import {
  Button,
  Callout,
  Disclosure,
  Divider,
  FormField,
  Input,
  Skeleton,
  Text,
  InlineCode,
} from "@crewlethq/ui";
import { useNavigator, useRoute } from "~/app/router.tsx";
import { currentReader } from "~/lib/reader.ts";
import { fmtWait } from "~/lib/format.ts";
import {
  forgetIssuerNext,
  goToIssuer,
  issuerNext,
  issuerOutcome,
  rememberIssuerNext,
} from "~/lib/issuer.ts";
import { refusalText } from "~/lib/refusal.ts";
import { useSignedIn, type SignedInAs } from "~/lib/session.ts";
import {
  auth,
  currentSessionNeed,
  RestError,
  throttledWaitMs,
  type AuthConfig,
  type SessionAnswer,
} from "~/protocol/index.ts";
import { SignInPage } from "./SignInPage.tsx";

/** What `/auth/config` said, or that it could not be read: the ordinary page then. */
type Posture = AuthConfig | "unread" | undefined;

export function SignIn() {
  const query = useRoute().query;
  const issuerError = query.get("issuer_error");
  const returned = query.get("issuer") === "signed_in";
  // A RETURN FROM THE ISSUER carries no `next`: it was kept in this tab.
  const next = query.get("next") ?? (issuerError !== null || returned ? issuerNext() : null);
  if (returned) return <IssuerReturned next={next} />;
  if (issuerError === "issuer_second_factor") return <IssuerFactor next={next} />;
  return <WaysIn next={next} issuerError={issuerError} />;
}

function WaysIn({ next, issuerError }: { next: string | null; issuerError: string | null }) {
  const query = useRoute().query;
  const typed = query.get("login") ?? "";
  const reset = query.get("after") === "reset";
  const signedIn = useSignedIn();
  const done = (answer: SignedInAs) => {
    forgetIssuerNext();
    signedIn(answer, next);
  };

  const [unclaimed, setUnclaimed] = useState(false);
  const [posture, setPosture] = useState<Posture>(undefined);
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

  useEffect(() => {
    let live = true;
    auth.firstPerson().then(
      (identity) => live && setUnclaimed(identity === "unclaimed"),
      // AN UNREAD ANSWER IS NOT "UNCLAIMED" — see the package doc.
      () => {},
    );
    auth.config().then(
      (answer) => live && setPosture(answer),
      // UNREAD IS THE ORDINARY PAGE: the engine still decides every sign-in.
      () => live && setPosture("unread"),
    );
    if (!routed) {
      auth.session().then(
        (session) => live && setCurrent(session),
        // NOBODY SIGNED IN is the engine's 401, which is why this screen is
        // usually open. Anything else — a node behind on the identity log
        // (503), a proxy's 401, a throttle, the network — says nothing about
        // this browser's session, so it stays unanswered and the page claims
        // nothing.
        (err: unknown) => {
          if (live && err instanceof RestError && err.needsSignIn) setCurrent(null);
        },
      );
    }
    return () => {
      live = false;
    };
  }, [routed]);

  const issuer = typeof posture === "object" && posture.issuer_sign_in;
  const passwords = typeof posture === "object" ? posture.password_sign_in : "everyone";
  const outcome = issuerError === null ? null : issuerOutcome(issuerError, "signIn");

  return (
    <SignInPage
      title="Sign in to Crewlet"
      lede={
        unclaimed
          ? "Nobody has joined yet. Sign in with an API token."
          : reset
            ? "Your password is set. Sign in below."
            : issuer
              ? "Sign in with your company’s single sign-on."
              : "Sign in with your login or email."
      }
    >
      {outcome && (
        <Callout variant="warning" role="alert" title={outcome.title}>
          {outcome.body}
        </Callout>
      )}
      {read && current === null && !outcome && (
        <Callout variant="warning" title="You were signed out">
          Your session ended. Sign in again.
        </Callout>
      )}
      {current && (
        <Callout
          variant="neutral"
          action={
            <Button size="small" variant="secondary" onClick={() => done(current)}>
              Continue as {current.login}
            </Button>
          }
        >
          Signed in as <InlineCode close=".">{current.login}</InlineCode> Signing in here switches
          accounts.
        </Callout>
      )}
      {posture === undefined ? (
        <Skeleton variant="text" rows={3} label="Reading how this company signs people in" />
      ) : unclaimed ? (
        <>
          <Callout variant="neutral" title="Getting started">
            Sign in with your API token, then invite yourself from Company › Structure.
            {issuer && " Join from your invitation with single sign-on."}
          </Callout>
          <TokenForm open onSignedIn={done} />
          {/* THE TOKEN IS THE ONLY WAY IN before anybody joins, so a password
              form the company serves waits folded below it. */}
          {passwords !== "off" && (
            <Disclosure title="Sign in with a password instead" size="compact" variant="aside">
              <PasswordForm focus={false} typed={typed} onSignedIn={done} />
            </Disclosure>
          )}
        </>
      ) : (
        <>
          {issuer && <IssuerButton next={next} again={outcome?.retry === true} />}
          {issuer ? (
            <IssuerPasswords passwords={passwords} reset={reset} typed={typed} onSignedIn={done} />
          ) : (
            <PasswordForm focus typed={typed} onSignedIn={done} />
          )}
          <TokenForm open={false} onSignedIn={done} />
        </>
      )}
    </SignInPage>
  );
}

/**
 * The password form beside single sign-on, as the company's
 * `password_sign_in` allows it: open for everyone, folded for administrators,
 * or absent. A password just set from a reset link is offered open whatever
 * the policy: where passwords are off its one use is setting up a second factor.
 */
function IssuerPasswords({
  passwords,
  reset,
  typed,
  onSignedIn,
}: {
  passwords: AuthConfig["password_sign_in"];
  reset: boolean;
  typed: string;
  onSignedIn: (answer: SignedInAs) => void;
}) {
  if (reset) {
    return (
      <>
        <Divider label="or" align="center" />
        {passwords !== "everyone" && (
          <Text as="p" variant="caption" tone="secondary">
            Sign in with the password you just set to set up two-step verification. After that, use
            single sign-on.
          </Text>
        )}
        <PasswordForm focus typed={typed} onSignedIn={onSignedIn} />
      </>
    );
  }
  switch (passwords) {
    case "everyone":
      return (
        <>
          <Divider label="or" align="center" />
          <PasswordForm focus={false} typed={typed} onSignedIn={onSignedIn} />
        </>
      );
    case "admins":
      return (
        <Disclosure
          title="Admins: sign in with a password"
          size="compact"
          variant="aside"
          defaultOpen={typed !== ""}
        >
          <Text as="p" variant="caption" tone="secondary">
            For when single sign-on is down. Everyone else signs in with single sign-on.
          </Text>
          <PasswordForm focus={false} typed={typed} onSignedIn={onSignedIn} />
        </Disclosure>
      );
    case "off":
      return null;
  }
}

/**
 * The way in through the node's issuer: one press, which asks the engine
 * where to go and leaves for it, saying first where the person is going.
 */
function IssuerButton({ next, again }: { next: string | null; again: boolean }) {
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);

  async function go() {
    if (busy) return;
    setBusy(true);
    setRefusal(null);
    try {
      const { authorization_url } = await auth.issuerStart();
      // BUSY UNTIL THE PAGE IS GONE: a second press would start a second flight.
      rememberIssuerNext(next);
      goToIssuer(authorization_url);
    } catch (err) {
      setRefusal(refusalText(err));
      setBusy(false);
    }
  }

  return (
    <div className="signin-form">
      <Text as="p" variant="body">
        You’ll sign in on your company’s single sign-on page, then come back here.
      </Text>
      {refusal && (
        <Callout variant="danger" role="alert">
          {refusal}
        </Callout>
      )}
      <Button variant="primary" disabled={busy} onClick={() => void go()}>
        {busy
          ? "Opening single sign-on"
          : again
            ? "Try single sign-on again"
            : "Continue with single sign-on"}
      </Button>
    </div>
  );
}

/**
 * `?issuer=signed_in`: the issuer's return opened a session, which is carried
 * on as any sign-in's answer is, once `/auth/session` says whose it is.
 */
function IssuerReturned({ next }: { next: string | null }) {
  const signedIn = useSignedIn();
  const nav = useNavigator();
  const [refusal, setRefusal] = useState<string | null>(null);
  // THE LATEST HAND-OVER, read when the answer lands: the read is made once
  // per return, never again because a callback's identity changed.
  const carryOn = useRef(signedIn);
  carryOn.current = signedIn;

  useEffect(() => {
    let live = true;
    auth.session().then(
      (session) => {
        if (!live) return;
        forgetIssuerNext();
        carryOn.current(session, next);
      },
      (err: unknown) => live && setRefusal(refusalText(err)),
    );
    return () => {
      live = false;
    };
  }, [next]);

  if (refusal === null) {
    return (
      <SignInPage title="Signing you in">
        <Skeleton variant="text" rows={2} label="Finishing single sign-on" />
      </SignInPage>
    );
  }
  return (
    <SignInPage title="That sign-in didn’t finish">
      <Callout
        variant="warning"
        role="alert"
        action={
          <Button size="small" variant="secondary" onClick={() => nav.replace(["login"], {})}>
            Sign in again
          </Button>
        }
      >
        {refusal}
      </Callout>
    </SignInPage>
  );
}

/**
 * `?issuer_error=issuer_second_factor`: single sign-on said who this is, and
 * the company asks their own code too. The engine holds the issuer's sign-in
 * in a short-lived sealed cookie this page never reads; the code opens it.
 */
function IssuerFactor({ next }: { next: string | null }) {
  const signedIn = useSignedIn();
  const nav = useNavigator();
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const [left, hold] = useWait();
  const waiting = left > 0;
  const ready = code.trim() !== "";

  async function submit() {
    if (busy || waiting || !ready) return;
    setBusy(true);
    setRefusal(null);
    try {
      const answer = await auth.issuerFactor(code.trim());
      forgetIssuerNext();
      signedIn(answer, next);
    } catch (err) {
      const held =
        err instanceof RestError && err.status === 429
          ? throttledWaitMs(err.retryAfterSeconds)
          : null;
      if (held !== null) hold(held);
      // A CODE IS SPENT OR WRONG after one try: it is not left to be sent again.
      setCode("");
      setRefusal(refusalText(err, held === null ? undefined : held / 1000));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SignInPage
      title="Enter your code"
      lede="Single sign-on confirmed who you are. This company also asks for a code from your authenticator app."
    >
      <form
        className="signin-form"
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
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
        {refusal && (
          <Callout variant="danger" role="alert">
            {refusal}
          </Callout>
        )}
        <Button type="submit" variant="primary" disabled={busy || waiting || !ready}>
          {busy ? "Signing in" : waiting ? `Try again ${fmtWait(left)}` : "Continue"}
        </Button>
        <Text as="p" variant="caption" tone="secondary">
          Took too long?{" "}
          <Button size="small" variant="ghost" onClick={() => nav.replace(["login"], {})}>
            Start over
          </Button>
        </Text>
      </form>
    </SignInPage>
  );
}

/**
 * The whole seconds until a throttled attempt is looked at again, 0 when there
 * is no wait, and the way to hold the next attempt for a wait in milliseconds.
 * It ticks once a second, so the button can count it down.
 */
function useWait(): [number, (ms: number) => void] {
  const [until, setUntil] = useState(0);
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (until === 0) return;
    const timer = setInterval(() => {
      const tick = Date.now();
      setNow(tick);
      if (tick >= until) setUntil(0);
    }, 1000);
    return () => clearInterval(timer);
  }, [until]);
  const left = until === 0 ? 0 : Math.max(0, Math.ceil((until - now) / 1000));
  return [
    left,
    (ms) => {
      // A ZERO IS "NOW" (`throttledWaitMs`): nothing to hold.
      if (!(ms > 0)) return;
      const start = Date.now();
      setNow(start);
      setUntil(start + ms);
    },
  ];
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
