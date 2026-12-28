/**
 * The company's single sign-on, on the screens outside the frame: the button
 * that leaves for it, why a browser came back, and the code a company asks for
 * after it (ADR-0185).
 *
 * # Nothing leaves without a press
 *
 * Every way to the issuer is a button. An issuer that still holds a session
 * signs somebody in without asking, so a page that went there on its own would
 * sign a person back in the moment they had signed out.
 *
 * # Below the form, never above it
 *
 * Whether the company has one is the engine's to say (`GET /auth/config`), and
 * the form does not wait to hear it: it takes the focus as the page opens, and
 * a button arriving above it would move it under the hands of whoever is
 * typing. A read that fails, or has not answered, is a company without one, so
 * the page is the one it always was.
 */

import { useEffect, useState } from "react";
import { Button, Callout, Divider, FormField, Input } from "@crewlethq/ui";
import { useNavigator, useRoute } from "~/app/router.tsx";
import type { IssuerStarted } from "~/contract/identity.ts";
import { fmtWait } from "~/lib/format.ts";
import { leaveForIssuer, takeIssuerNext } from "~/lib/issuerReturn.ts";
import { refusalText } from "~/lib/refusal.ts";
import type { SignedInAs } from "~/lib/session.ts";
import { useRest } from "~/lib/useRest.ts";
import { auth, engineWaitMs, RestError, throttledWaitMs } from "~/protocol/index.ts";
import { SignInPage } from "./SignInPage.tsx";
import { useWait } from "./useWait.ts";

/** Whether this company signs people in through an issuer, false until it says so. */
export function useIssuerSignIn(): boolean {
  const config = useRest("/auth/config", (signal) => auth.config(signal));
  return config.data?.issuer_sign_in === true;
}

/**
 * Why the browser came back from the issuer without a session: the landing
 * address's `issuer_error`, or null.
 *
 * TAKEN OFF THE ADDRESS ONCE READ, so a reload, a bookmark or a link somebody
 * copied does not tell an old story.
 */
export function useIssuerError(): string | null {
  return useOnceInAddress("issuer_error");
}

/** Whether the browser came back having linked the account: `issuer=linked`, read once too. */
export function useIssuerLinked(): boolean {
  return useOnceInAddress("issuer") === "linked";
}

/** What the address said of `name` as the page opened, taken off it. */
function useOnceInAddress(name: string): string | null {
  const route = useRoute();
  const nav = useNavigator();
  const [said] = useState(() => route.query.get(name));
  useEffect(() => {
    if (!route.query.has(name)) return;
    const query = new URLSearchParams(route.query);
    query.delete(name);
    nav.replace(route.path, query);
  }, [route, nav, name]);
  return said;
}

/** The wait a refused start or code names, or null: a throttle's or an outage's. */
function waitOf(err: unknown): number | null {
  if (err instanceof RestError && err.status === 429) return throttledWaitMs(err.retryAfterSeconds);
  return engineWaitMs(err);
}

/** One press that leaves for the issuer: whether it is out, and why it did not go. */
export interface IssuerStart {
  busy: boolean;
  /** The whole seconds another press is held for, 0 when it is not. */
  left: number;
  refusal: string | null;
  /** Ask the engine where to go, null where the form is not ready to, and go. */
  go: (start: () => Promise<IssuerStarted> | null) => Promise<void>;
}

export function useIssuerStart({
  next,
  onRefused,
}: {
  /** The page to go on to once signed in, or null for where the issuer returns to. */
  next: string | null;
  /** A refusal the page draws itself: true once it has. */
  onRefused?: (err: unknown) => boolean;
}): IssuerStart {
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const [left, hold] = useWait();
  const waiting = left > 0;

  // BACK FROM THE ISSUER WITH THE PAGE AS IT WAS LEFT, which a browser may keep
  // whole: the button is pressed in it for good, and the page it was going to
  // would be taken by whatever the tab boots next.
  useEffect(() => {
    const shown = (e: PageTransitionEvent) => {
      if (!e.persisted) return;
      takeIssuerNext();
      setBusy(false);
    };
    window.addEventListener("pageshow", shown);
    return () => window.removeEventListener("pageshow", shown);
  }, []);

  async function go(start: () => Promise<IssuerStarted> | null) {
    if (busy || waiting) return;
    const started = start();
    if (started === null) return;
    setBusy(true);
    setRefusal(null);
    try {
      // STILL BUSY as the browser leaves: the page stands until the issuer's
      // answers, and a second press would begin a second sign-in.
      leaveForIssuer((await started).authorization_url, next);
    } catch (err) {
      setBusy(false);
      if (onRefused?.(err)) return;
      // A CONFIRMATION THEY CANCELLED is their own no: nothing to say of it.
      if (err instanceof RestError && err.code === "step_up_required") return;
      const held = waitOf(err);
      if (held !== null) hold(held);
      setRefusal(refusalText(err, held === null ? undefined : held / 1000));
    }
  }

  return { busy, left, refusal, go };
}

export function SingleSignOn({
  label,
  next,
  start,
  onRefused,
}: {
  /** What pressing it does: "Continue with…", "Join with…". */
  label: string;
  /** The page to go on to once signed in, or null for the front page. */
  next: string | null;
  /** Ask the engine where to go, or null where the form is not ready to. */
  start: () => Promise<IssuerStarted> | null;
  /** A refusal the page draws itself: true once it has. */
  onRefused?: (err: unknown) => boolean;
}) {
  const { busy, left, refusal, go } = useIssuerStart({ next, onRefused });
  const waiting = left > 0;
  return (
    <div className="signin-form">
      <Divider label="or" align="center" />
      <Button variant="secondary" disabled={busy || waiting} onClick={() => void go(start)}>
        {busy ? "Opening single sign-on" : waiting ? `Try again ${fmtWait(left)}` : label}
      </Button>
      {refusal && (
        <Callout variant="danger" role="alert">
          {refusal}
        </Callout>
      )}
    </div>
  );
}

/**
 * The code a company asks for after the issuer's sign-in. The browser holds
 * what the issuer proved in a cookie for a few minutes; a wrong code leaves it
 * for another try, and once it is over the engine says to start again.
 */
export function IssuerFactor({
  onSignedIn,
  onStartAgain,
}: {
  onSignedIn: (answer: SignedInAs) => void;
  onStartAgain: () => void;
}) {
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
      onSignedIn(await auth.issuerFactor(code.trim()));
    } catch (err) {
      const held = waitOf(err);
      if (held !== null) hold(held);
      setCode("");
      setRefusal(refusalText(err, held === null ? undefined : held / 1000));
    } finally {
      setBusy(false);
    }
  }

  return (
    <SignInPage title="Enter your code" lede="Your company asks for it after single sign-on.">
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
          {busy ? "Signing in" : waiting ? `Try again ${fmtWait(left)}` : "Sign in"}
        </Button>
      </form>
      <div>
        <Button size="small" variant="ghost" onClick={onStartAgain}>
          Start again
        </Button>
      </div>
    </SignInPage>
  );
}
