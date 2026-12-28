/**
 * The one step-up ceremony: confirm who you are, and the refused request goes
 * through.
 *
 * # One dialog, and no screen draws its own
 *
 * The engine asks for a fresh proof of identity before the gestures that
 * change what a company is — its configuration, its credentials, how somebody
 * signs in, who is in its directory — and refuses them `403
 * step_up_required`, naming its one window (`sign_in.step_up_seconds`).
 * Every screen's writes go through `protocol/rest.ts`, which asks here and
 * REPLAYS the refused request once the person has confirmed, so a form being
 * saved is saved rather than lost to a refusal. Mounted once, beside the
 * frame and outside it, because the enrolment screen asks for a step-up too
 * and it is drawn outside the frame.
 *
 * # What confirming does to the session
 *
 * `POST /auth/step-up` ENDS the session it was given and answers a fresh one,
 * whose cookie the browser now holds. The engine closes every socket the old
 * session opened `4401`, and the socket dials again once this tab's requests
 * — the step-up's own answer among them — have settled, with the new cookie
 * (`protocol/socket.ts`). Nothing here re-dials it.
 *
 * # A session single sign-on opened is confirmed with a code alone
 *
 * The engine takes no password from one (ADR-0185), whether its person holds
 * one or not, so the dialog asks for the code only. Somebody with no second
 * factor has nothing to confirm with, and is told so with no field to fill:
 * the way on is an administrator's sign-in link.
 *
 * # When confirming cannot work
 *
 * A session the engine no longer accepts is not confirmed here: its `401` is
 * noted by the transport and the application goes to the sign-in, so this
 * dialog closes and the refused request is reported as refused. The rest —
 * a wrong password, a code, a wait — are the engine's own words in the
 * dialog, which stays open for another try.
 */

import { useEffect, useRef, useState } from "react";
import { Button, Callout, FormField, Input, Skeleton, Text } from "@crewlethq/ui";
import { Modal } from "~/components/Modal.tsx";
import { ShieldUserGlyph } from "@crewlethq/icons/glyphs";
import { refusalText } from "~/lib/refusal.ts";
import { openedByIssuer } from "~/lib/session.ts";
import { STILL_WORKING } from "~/lib/waiting.ts";
import { useRest } from "~/lib/useRest.ts";
import {
  auth,
  currentSessionNeed,
  rest,
  RestError,
  setStepUpConfirmer,
  type SessionAnswer,
} from "~/protocol/index.ts";

/**
 * Whether this person holds an authenticator app — the second factor the
 * engine asks a step-up's code for — read from their own credentials (`GET
 * /iam/credentials`, which is the Account page's read), or null while that is
 * not known.
 *
 * ASKED, because the dialog said "Code (optional)" to somebody who holds one,
 * and a password-only Confirm was then refused for the code it had said was
 * optional. Unknown — the read failed, or a session that may only enrol a
 * factor is refused it — stays optional, and the engine's refusal says what it
 * wants.
 *
 * `factor` is whether they hold ANY second factor, the app or recovery codes
 * alone: holding neither, the Code field is not drawn at all, since most
 * people hold no factor and a field they can never fill is one too many.
 *
 * `reading` is whether the answer, or that there is none, is still to come.
 */
function useSecondFactor(): {
  held: { app: boolean; factor: boolean } | null;
  reading: boolean;
} {
  const read = useRest("/iam/credentials", async (signal) => {
    const answer = (await rest.get("/iam/credentials", signal)) as {
      credentials?: { method?: string; revoked?: boolean }[] | null;
    } | null;
    const live = (answer?.credentials ?? []).filter((c) => !c.revoked);
    const app = live.some((c) => c.method === "totp");
    return { app, factor: app || live.some((c) => c.method === "recovery") };
  });
  return { held: read.data, reading: read.data === null && read.error === null };
}

/**
 * The session this browser holds, or null until it is known: its login is the
 * account a password manager files the confirmation under, and what opened it
 * decides what it is confirmed with.
 *
 * READ HERE, not from the frame's viewer, because the host is mounted outside
 * the frame (the enrolment screen asks for a step-up too).
 */
function useSignedInSession(): SessionAnswer | null {
  return useRest("/auth/session", (signal) => auth.session(signal)).data;
}

export function StepUpHost() {
  // ASKING, and who asked where it was not the person's own press ("" for them).
  const [asking, setAsking] = useState<{ requestedBy: string } | null>(null);
  // THE ANSWER THE TRANSPORT IS WAITING ON. A ref rather than state, because
  // settling it is a side effect of closing the dialog, not something to
  // render — and it must be settled whichever way the dialog goes, the host
  // unmounting included, or the request behind it waits for ever.
  const settle = useRef<((confirmed: boolean) => void) | null>(null);

  useEffect(() => {
    const uninstall = setStepUpConfirmer(
      (requestedBy) =>
        new Promise<boolean>((resolve) => {
          settle.current = resolve;
          setAsking({ requestedBy: requestedBy ?? "" });
        }),
    );
    return () => {
      uninstall();
      settle.current?.(false);
      settle.current = null;
    };
  }, []);

  if (!asking) return null;

  const done = (confirmed: boolean) => {
    settle.current?.(confirmed);
    settle.current = null;
    setAsking(null);
  };

  return <StepUpDialog requestedBy={asking.requestedBy} onDone={done} />;
}

/** The step-up ceremony's state: the person's answers, its wait, and the engine's refusal. */
interface Ceremony {
  password: string;
  setPassword: (v: string) => void;
  code: string;
  setCode: (v: string) => void;
  busy: boolean;
  refusal: string | null;
  needsCode: boolean;
  showCode: boolean;
  /** What a session single sign-on opened is confirmed with, or null for any other. */
  issuer: "reading" | "app" | "recovery" | "nothing" | null;
  ready: boolean;
  login: string;
  confirm: () => Promise<void>;
}

/**
 * THE CEREMONY: the person's answers, the engine's refusal and its wait.
 * `onDone` hears true once the engine accepted the proof, false once there is
 * nothing left to confirm (the session itself was refused).
 */
function useCeremony(onDone: (confirmed: boolean) => void): Ceremony {
  const [password, setPassword] = useState("");
  const [code, setCode] = useState("");
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<string | null>(null);
  const { held, reading } = useSecondFactor();
  const session = useSignedInSession();
  const login = session?.login ?? "";
  const byIssuer = session === null ? openedByIssuer() : session.opened_by_issuer;
  // ONE THAT MAY ONLY ENROL holds no factor yet, and is refused the list.
  const enrols = session?.status === "second_factor_enrolment_required";
  const issuer = !byIssuer
    ? null
    : enrols || held?.factor === false
      ? "nothing"
      : reading
        ? "reading"
        : held !== null && !held.app
          ? "recovery"
          : "app";
  const needsCode = held?.app === true;
  // UNKNOWN STAYS DRAWN, optional: the engine's refusal says what it wants.
  const showCode = held === null || held.factor;
  const ready =
    issuer !== null
      ? (issuer === "app" || issuer === "recovery") && code.trim() !== ""
      : password !== "" && (!needsCode || code.trim() !== "");

  async function confirm() {
    if (busy || !ready) return;
    const withCode = code.trim() !== "";
    setBusy(true);
    setRefusal(null);
    try {
      await auth.stepUp(
        issuer !== null
          ? { code: code.trim() }
          : { password, ...(code.trim() ? { code: code.trim() } : {}) },
      );
      onDone(true);
    } catch (err) {
      // THE SESSION ITSELF WAS REFUSED, which the transport has noted and
      // the application is already acting on: there is nothing left here to
      // confirm.
      if (currentSessionNeed() !== null) {
        onDone(false);
        return;
      }
      setCode("");
      // A CONFIRMATION, NOT A SIGN-IN: the engine answers a wrong password
      // and a wrong code with the sign-in's one refusal ("Those sign-in
      // details were not accepted"), worded for a form this person is not
      // on. Said here as the confirmation it was — still one sentence for
      // either, since which of the two was wrong is not the engine's to say.
      setRefusal(
        err instanceof RestError && !err.unanswered && err.code === "sign_in_refused"
          ? issuer !== null
            ? "Wrong code. Try again."
            : withCode || needsCode
              ? "Wrong password or code. Try again."
              : "Wrong password. Try again."
          : refusalText(err),
      );
    } finally {
      setBusy(false);
    }
  }
  return {
    password,
    setPassword,
    code,
    setCode,
    busy,
    refusal,
    needsCode,
    showCode,
    issuer,
    ready,
    login,
    confirm,
  };
}

/** What a session single sign-on opened is confirmed with: a code, or nothing at all. */
function IssuerFields({ c }: { c: Ceremony }) {
  if (c.issuer === "nothing") {
    return (
      <Text as="p" variant="body">
        After single sign-on, only a code from two-step verification confirms it’s you, and you
        haven’t set it up. Ask an admin for a sign-in link.
      </Text>
    );
  }
  if (c.issuer === "reading") {
    return <Skeleton variant="text" rows={2} label="Reading how you confirm it’s you" />;
  }
  return (
    <>
      <Text as="p" variant="body">
        Enter {c.issuer === "app" ? "a code from your app" : "a recovery code"} to continue.
      </Text>
      <FormField
        label="Code"
        helper={
          c.issuer === "app"
            ? "The current code from your app, or a recovery code."
            : "One of the recovery codes you saved."
        }
      >
        {(field) => (
          <Input
            id={field.id}
            aria-describedby={field.describedBy}
            autoComplete="one-time-code"
            autoFocus
            spellCheck={false}
            width="full"
            value={c.code}
            onChange={(e) => c.setCode(e.target.value)}
          />
        )}
      </FormField>
      <CeremonyRefusal c={c} />
    </>
  );
}

function CeremonyRefusal({ c }: { c: Ceremony }) {
  if (!c.refusal) return null;
  return (
    <Callout variant="danger" role="alert">
      {c.refusal}
    </Callout>
  );
}

/** The ceremony's fields: the account, the password, the code where one is held, and the refusal. */
function CeremonyFields({ c }: { c: Ceremony }) {
  if (c.issuer !== null) return <IssuerFields c={c} />;
  return (
    <>
      {/* THE ACCOUNT THIS PASSWORD BELONGS TO, for a password manager. A
          password form with no username field reads to one as a new login,
          and it offers to save it. Bitwarden's offer is a bar over the top
          right of the page that renders blank here, so it sat invisible over
          the assistant's drawer and took every press there. Named, the
          confirmation matches the login the manager already holds. */}
      <input hidden readOnly type="text" name="username" autoComplete="username" value={c.login} />
      <Text as="p" variant="body">
        Enter your password{c.needsCode ? " and a code from your app" : ""} to continue.
      </Text>
      <FormField label="Password">
        {(field) => (
          <Input
            id={field.id}
            aria-describedby={field.describedBy}
            type="password"
            autoComplete="current-password"
            autoFocus
            width="full"
            value={c.password}
            onChange={(e) => c.setPassword(e.target.value)}
          />
        )}
      </FormField>
      {c.showCode && (
        <FormField
          label="Code"
          optional={!c.needsCode}
          helper="The current code from your app, or a recovery code."
        >
          {(field) => (
            <Input
              id={field.id}
              aria-describedby={field.describedBy}
              autoComplete="one-time-code"
              spellCheck={false}
              width="full"
              value={c.code}
              onChange={(e) => c.setCode(e.target.value)}
            />
          )}
        </FormField>
      )}
      <CeremonyRefusal c={c} />
    </>
  );
}

/** The ceremony's two buttons, Cancel and Confirm, or a way out where there is nothing to confirm with. */
function CeremonyButtons({ c, onCancel }: { c: Ceremony; onCancel: () => void }) {
  if (c.issuer === "nothing") return <Button onClick={onCancel}>Close</Button>;
  return (
    <>
      <Button variant="ghost" onClick={onCancel} disabled={c.busy}>
        Cancel
      </Button>
      <Button type="submit" variant="primary" disabled={c.busy || !c.ready}>
        {c.busy ? "Confirming" : "Confirm"}
      </Button>
    </>
  );
}

function StepUpDialog({
  requestedBy,
  onDone,
}: {
  /** Who asked, said in one line; "" for the person's own press. */
  requestedBy: string;
  onDone: (confirmed: boolean) => void;
}) {
  const c = useCeremony(onDone);
  return (
    <Modal
      open
      title="Confirm it’s you"
      icon={<ShieldUserGlyph size="md" />}
      onClose={() => onDone(false)}
      dismissable={!c.busy}
      closeDisabledReason={STILL_WORKING}
      size="sm"
      stackBody
      onSubmit={() => void c.confirm()}
      footer={<CeremonyButtons c={c} onCancel={() => onDone(false)} />}
    >
      {requestedBy ? (
        <Text as="p" variant="caption" tone="secondary">
          {requestedBy}
        </Text>
      ) : null}
      <CeremonyFields c={c} />
    </Modal>
  );
}
