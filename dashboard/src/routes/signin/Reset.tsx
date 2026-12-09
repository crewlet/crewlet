/**
 * `#/reset/<id>.<secret>` — choosing a password from the one-time link an
 * administrator sent: a RESET for somebody who has a password, or the FIRST
 * password of a person an administrator created on a seat.
 *
 * # It is the invitation's screen again, for the invitation's reasons
 *
 * The engine mints `<external_url>/dashboard#/reset/<id>.<secret>`, the whole
 * credential in the FRAGMENT, which no browser sends to a server. The id goes
 * in the route's path and the secret BESIDE it — the `X-Crewlet-Reset-Secret`
 * header for the view, the body for the spend (`protocol/auth.ts`) — never in
 * a request URL. Opening it spends nothing, because a mail client prefetching
 * or a preview card follows the same URL; only the form's POST sets a password.
 *
 * # One answer for every link that no longer works
 *
 * Spent, revoked, past its deadline, a secret that is not the link's, an id
 * nobody issued, a person suspended since: the engine answers all of them
 * `410` in the same bytes, so this screen has one sentence for them too — the
 * engine's — and one remedy: ask an administrator for a new link. It names no
 * lifetime: a reset lasts a day and a first password link a week, and a link
 * that no longer opens does not say which it was.
 *
 * # A first password is not a reset
 *
 * The view says which (`first`, `contract/identity.ts`). A reset replaces a
 * password and ends every session its person held; a first password ends
 * nothing, because there was nothing to end — and told that it would, a person
 * just created on their seat read their first sign-in as a lock-out.
 *
 * # Where the company signs people in through its issuer, it sets up a factor
 *
 * The view says whether the person may sign in with the password it sets
 * (`password`). Where the company's `password_sign_in` refuses them, the
 * password's one use is setting up two-step verification, which the engine
 * lets it do once, and the screens say so: the person sets it, signs in with
 * it to set up their app, and signs in with single sign-on after that.
 *
 * # It signs nobody in
 *
 * Setting the password opens no session: they sign in next, where a second
 * factor they hold still applies — which a session handed out by the link
 * would skip — and a reset ends every session they held, on every device. So
 * the screen ends on a button to the sign-in form rather than in the product.
 */

import { useCallback, useEffect, useState } from "react";
import { Button, Callout, Skeleton } from "@crewlethq/ui";
import { useNavigator } from "~/app/router.tsx";
import { refusalText } from "~/lib/refusal.ts";
import type { ResetView } from "~/contract/identity.ts";
import { auth, RestError } from "~/protocol/index.ts";
import { parseLink } from "./link.ts";
import { NewPasswordFields, newPasswordReady } from "./NewPassword.tsx";
import { SignInPage } from "./SignInPage.tsx";

type Read =
  | { state: "loading" }
  | { state: "ready"; view: ResetView }
  | { state: "spent"; sentence: string }
  | { state: "failed"; sentence: string }
  | { state: "set"; login: string; first: boolean; password: boolean };

export function Reset({ link }: { link: string }) {
  const nav = useNavigator();
  const parsed = parseLink(link);
  if (!parsed) {
    return (
      <SignInPage title="This password link is incomplete" lede="Copy the whole link.">
        <Button variant="secondary" onClick={() => nav.to(["login"])}>
          Go to sign in
        </Button>
      </SignInPage>
    );
  }
  return <ResetLink id={parsed.id} secret={parsed.secret} />;
}

function ResetLink({ id, secret }: { id: string; secret: string }) {
  const [read, setRead] = useState<Read>({ state: "loading" });

  const load = useCallback(() => {
    setRead({ state: "loading" });
    let live = true;
    auth.viewReset(id, secret).then(
      (view) => live && setRead({ state: "ready", view }),
      (err: unknown) => {
        if (!live) return;
        // SPENT ON THE ENGINE'S WORD ALONE: a 410 something in front of it
        // wrote says nothing of the link ([RestError.unanswered]).
        if (err instanceof RestError && err.status === 410 && !err.unanswered) {
          setRead({ state: "spent", sentence: err.sentence || refusalText(err) });
        } else {
          setRead({ state: "failed", sentence: refusalText(err) });
        }
      },
    );
    return () => {
      live = false;
    };
  }, [id, secret]);

  useEffect(load, [load]);

  switch (read.state) {
    case "loading":
      return (
        <SignInPage title="Opening your password link">
          <Skeleton variant="text" rows={3} label="Reading the password link" />
        </SignInPage>
      );
    case "spent":
      return <Spent sentence={read.sentence} />;
    case "failed":
      return (
        // NOTHING WAS DECIDED ABOUT THE LINK, so it is not called bad.
        <SignInPage title="Your password link could not be read">
          <Callout
            variant="warning"
            role="alert"
            action={
              <Button size="small" variant="secondary" onClick={load}>
                Try again
              </Button>
            }
          >
            {read.sentence} Not used. Try again.
          </Callout>
        </SignInPage>
      );
    case "set":
      return <PasswordIsSet login={read.login} first={read.first} password={read.password} />;
    case "ready":
      return (
        <Choose
          id={id}
          secret={secret}
          view={read.view}
          onSpent={(sentence) => setRead({ state: "spent", sentence })}
          onSet={(login) =>
            setRead({
              state: "set",
              login,
              first: read.view.first === true,
              password: read.view.password,
            })
          }
        />
      );
  }
}

function Spent({ sentence }: { sentence: string }) {
  const nav = useNavigator();
  return (
    <SignInPage
      title="This password link can’t be used"
      lede={`${sentence} Already set your password? Sign in.`}
    >
      <Button variant="secondary" onClick={() => nav.to(["login"])}>
        Sign in
      </Button>
    </SignInPage>
  );
}

function PasswordIsSet({
  login,
  first,
  password,
}: {
  login: string;
  first: boolean;
  password: boolean;
}) {
  const nav = useNavigator();
  return (
    <SignInPage
      title={first ? "You’re all set" : "Your password is set"}
      lede={
        !password
          ? `Sign in as ${login} with it to set up two-step verification. After that, use single sign-on.`
          : first
            ? `Sign in as ${login}.`
            : `Password changed. Sign in as ${login} with your new password.`
      }
    >
      {/* WITH THE LOGIN, AND SAYING WHERE THEY CAME FROM: the sign-in was a
          blank form under a sentence about an invitation, to somebody who had
          just been told which login to use. */}
      <Button variant="primary" onClick={() => nav.to(["login"], { login, after: "reset" })}>
        Sign in
      </Button>
    </SignInPage>
  );
}

function Choose({
  id,
  secret,
  view,
  onSpent,
  onSet,
}: {
  id: string;
  secret: string;
  view: ResetView;
  onSpent: (sentence: string) => void;
  onSet: (login: string) => void;
}) {
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);

  const floor = view.min_password_length;

  async function submit() {
    setTried(true);
    if (busy || !newPasswordReady(password, confirm, floor)) return;
    setBusy(true);
    setRefusal(null);
    try {
      const answer = await auth.spendReset(id, { secret, password });
      onSet(answer.login || view.login);
    } catch (err) {
      if (err instanceof RestError && err.status === 410 && !err.unanswered) {
        onSpent(err.sentence || refusalText(err));
        return;
      }
      setRefusal(refusalText(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SignInPage
      title={view.first ? "Choose your password" : "Choose a new password"}
      lede={
        view.first ? (
          <>
            You’ll sign in as <strong>{view.login}</strong>.
          </>
        ) : (
          "This signs you out everywhere."
        )
      }
    >
      {!view.password && (
        <Callout variant="neutral">
          This company signs you in with single sign-on. This password only lets you set up two-step
          verification.
        </Callout>
      )}
      <form
        className="signin-form"
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
      >
        {/* FOR A PASSWORD MANAGER, which files a new password under the
            field named `username` beside it. */}
        <input
          hidden
          readOnly
          type="text"
          name="username"
          autoComplete="username"
          value={view.login}
        />
        <NewPasswordFields
          floor={floor}
          password={password}
          confirm={confirm}
          onPassword={setPassword}
          onConfirm={setConfirm}
          tried={tried}
        />
        {refusal && (
          <Callout variant="danger" role="alert">
            {refusal}
          </Callout>
        )}
        <Button type="submit" variant="primary" disabled={busy}>
          {busy ? "Setting password" : "Set password"}
        </Button>
      </form>
    </SignInPage>
  );
}
